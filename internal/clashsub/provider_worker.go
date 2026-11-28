package clashsub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	nativeprovider "github.com/metacubex/mihomo/adapter/provider"
	"github.com/vmihailenco/msgpack/v5"
	"go.yaml.in/yaml/v3"
)

const (
	providerWorkerArg      = "--internal-clash-provider-overrides"
	providerWorkerTimeout  = 5 * time.Second
	providerWorkerMemory   = 192 << 20
	providerWorkerInput    = 2 * MaxDocumentBytes
	providerWorkerRejected = 3
)

var (
	providerWorkerSlot = make(chan struct{}, 1)
	errOverrideSize    = errors.New("provider override result exceeds the document size limit")
)

type providerWorkerInputData struct {
	Overrides map[string]any
	Dialer    string
	Nodes     []map[string]any
	Limit     int
}

type providerBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *providerBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		return 0, errOverrideSize
	}
	return b.buffer.Write(p)
}

func applyProviderInWorker(nodes []map[string]any, overrides map[string]any, dialer string, limit int) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerWorkerTimeout)
	defer cancel()
	select {
	case providerWorkerSlot <- struct{}{}:
		defer func() { <-providerWorkerSlot }()
	case <-ctx.Done():
		return nil, errors.New("provider override worker timed out")
	}
	// MessagePack retains integer and floating point types. Native yq distinguishes them.
	input := providerBuffer{limit: providerWorkerInput}
	data := providerWorkerInputData{Overrides: overrides, Dialer: dialer, Nodes: nodes, Limit: limit}
	if err := msgpack.NewEncoder(&input).Encode(data); err != nil {
		return nil, errors.New("provider override input is invalid or exceeds its size limit")
	}
	output, err := runProviderWorker(ctx, &input.buffer)
	if err != nil {
		return nil, err
	}
	var result []map[string]any
	// The worker emits JSON. The YAML decoder retains integral fields as integers,
	// including values too large to represent exactly with a float64.
	if err := yaml.Unmarshal(output, &result); err != nil || len(result) != len(nodes) {
		return nil, errors.New("invalid provider override worker response")
	}
	return result, nil
}

func runProviderWorker(ctx context.Context, input io.Reader) ([]byte, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, errors.New("could not locate provider override worker")
	}
	cmd := exec.CommandContext(ctx, self, providerWorkerArg)
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=96MiB", "GOTRACEBACK=none", "GORACE=atexit_sleep_ms=0"}
	cmd.WaitDelay = time.Second
	cmd.Stdin = input
	output := providerBuffer{limit: MaxDocumentBytes}
	diagnostic := providerBuffer{limit: 256}
	cmd.Stdout = &output
	cmd.Stderr = &diagnostic
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("provider override worker timed out: %w", ctx.Err())
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == providerWorkerRejected {
			if message := strings.TrimSpace(diagnostic.buffer.String()); message != "" {
				return nil, errors.New(message)
			}
		}
		return nil, errors.New("provider override worker could not finish within its resource limits")
	}
	return output.buffer.Bytes(), nil
}

func providerWorkerMain() int {
	time.AfterFunc(providerWorkerTimeout, func() { os.Exit(4) })
	if err := limitProviderWorkerMemory(); err != nil {
		fmt.Fprintln(os.Stderr, "could not apply the provider override memory limit")
		return providerWorkerRejected
	}
	var input providerWorkerInputData
	dec := msgpack.NewDecoder(io.LimitReader(os.Stdin, providerWorkerInput+1))
	if err := dec.Decode(&input); err != nil || input.Limit < 2 || input.Limit > MaxDocumentBytes {
		fmt.Fprintln(os.Stderr, "invalid provider override input")
		return providerWorkerRejected
	}
	o, err := compileProviderOverrides(input.Overrides)
	if err == nil {
		_, err = io.WriteString(os.Stdout, "[")
	}
	first := true
	if err == nil {
		err = o.transform(input.Nodes, input.Dialer, input.Limit, func(_ map[string]any, encoded []byte) error {
			if !first {
				if _, err := io.WriteString(os.Stdout, ","); err != nil {
					return err
				}
			}
			first = false
			_, err := os.Stdout.Write(encoded)
			return err
		})
	}
	if err == nil {
		_, err = io.WriteString(os.Stdout, "]")
	}
	if err != nil {
		// Only our fixed diagnostics and numeric indexes reach the parent; the
		// upstream expression's errors can contain arbitrary proxy credentials.
		fmt.Fprintln(os.Stderr, err)
		return providerWorkerRejected
	}
	return 0
}

func (o providerOverrides) transform(nodes []map[string]any, dialer string, limit int, emit func(map[string]any, []byte) error) error {
	var expressions []nativeprovider.OverrideExpr
	for i, source := range o.Expressions {
		expr, err := nativeprovider.NewOverrideExpr(source)
		if err != nil {
			return fmt.Errorf("invalid provider override-expr at index %d", i)
		}
		expressions = append(expressions, expr)
	}
	var patterns []*regexp2.Regexp
	for _, r := range o.Names {
		pattern, err := compileProxyRegex(r.Pattern)
		if err != nil {
			return errors.New("invalid proxy-name replacement pattern")
		}
		patterns = append(patterns, pattern)
	}
	total := 2 // opening and closing array
	for i, node := range nodes {
		proxy := maps.Clone(node)
		if dialer != "" {
			proxy["dialer-proxy"] = dialer
		}
		maps.Copy(proxy, o.fields)
		name, _ := proxy["name"].(string)
		for j, r := range patterns {
			var err error
			name, err = r.Replace(name, o.Names[j].Target, 0, -1)
			if err != nil {
				return errors.New("proxy-name replacement failed")
			}
			if len(name) > limit {
				return errOverrideSize
			}
		}
		if len(name)+len(o.Prefix)+len(o.Suffix) > limit {
			return errOverrideSize
		}
		proxy["name"] = o.Prefix + name + o.Suffix
		var encoded []byte
		var err error
		for j, expr := range expressions {
			if err := expr.Apply(proxy); err != nil {
				return fmt.Errorf("node %d failed override-expr at index %d", i+1, j)
			}
			encoded, err = json.Marshal(proxy)
			if err != nil {
				return fmt.Errorf("invalid node %d after override-expr at index %d", i+1, j)
			}
			if len(encoded) > limit {
				return errOverrideSize
			}
		}
		if encoded == nil {
			encoded, err = json.Marshal(proxy)
			if err != nil {
				return fmt.Errorf("invalid node %d after provider overrides", i+1)
			}
		}
		if i != 0 {
			total++
		}
		if len(encoded) > limit-total {
			return errOverrideSize
		}
		total += len(encoded)
		if err := emit(proxy, encoded); err != nil {
			return err
		}
	}
	return nil
}
