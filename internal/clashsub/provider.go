package clashsub

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/metacubex/mihomo/common/convert"
	"github.com/metacubex/mihomo/common/structure"
	"github.com/metacubex/mihomo/component/age"
	nativelog "github.com/metacubex/mihomo/log"
	"golang.org/x/net/http/httpguts"
)

func init() {
	// The upstream URI converter includes complete credentials in its warnings
	// for malformed links. Set its private logger once, before any imports run.
	nativelog.SetLevel(nativelog.SILENT)
	if len(os.Args) == 2 && os.Args[1] == providerWorkerArg {
		os.Exit(providerWorkerMain())
	}
}

var providerDecoder = structure.NewDecoder(structure.Option{TagName: "provider", WeaklyTypedInput: true})

// A provider's health-check, cache path and update timer belong to the client
// profile. This importer fetches via the outbound subscription's transport and
// stores the resulting nodes in its existing refresh transaction.
type Provider struct {
	Type          string           `provider:"type"`
	URL           string           `provider:"url,omitempty"`
	Path          string           `provider:"path,omitempty"`
	Header        http.Header      `provider:"header,omitempty"`
	Payload       []map[string]any `provider:"payload,omitempty"`
	SizeLimit     int64            `provider:"size-limit,omitempty"`
	AgeSecretKey  string           `provider:"age-secret-key,omitempty"`
	Filter        string           `provider:"filter,omitempty"`
	ExcludeFilter string           `provider:"exclude-filter,omitempty"`
	ExcludeType   string           `provider:"exclude-type,omitempty"`
	DialerProxy   string           `provider:"dialer-proxy,omitempty"`
	Override      map[string]any   `provider:"override,omitempty"`
}

func providerNodes(name, sourceURL string, raw map[string]any, fetch func(string, http.Header) ([]byte, error), allowFallback bool) ([]map[string]any, error) {
	var wrapped FetchProvider
	if fetch != nil {
		wrapped = func(target string, headers http.Header) (ProviderDocument, error) {
			data, err := fetch(target, headers)
			return ProviderDocument{URL: target, Body: data}, err
		}
	}
	reader := newProviderReader(sourceURL, wrapped, 2000, allowFallback)
	return reader.nodes(name, sourceURL, raw)
}

func (r *providerReader) nodes(name, sourceURL string, raw map[string]any) ([]map[string]any, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	r.path = append(r.path, name)
	defer func() { r.path = r.path[:len(r.path)-1] }()
	initialGroups := len(r.groups)
	// Header values are normally lists. A single value is equivalent to one
	// list element. Preserve the original numeric types inside proxy mappings.
	if header, ok := raw["header"].(map[string]any); ok {
		header = maps.Clone(header)
		for key, value := range header {
			if single, ok := value.(string); ok {
				header[key] = []string{single}
			}
		}
		raw = maps.Clone(raw)
		raw["header"] = header
	}
	var p Provider
	if err := providerDecoder.Decode(raw, &p); err != nil {
		return nil, fmt.Errorf("provider %q: invalid declaration", name)
	}
	for key, values := range p.Header {
		if !httpguts.ValidHeaderFieldName(key) {
			return nil, fmt.Errorf("provider %q: invalid HTTP header name", name)
		}
		for _, v := range values {
			if !httpguts.ValidHeaderFieldValue(v) {
				return nil, fmt.Errorf("provider %q: invalid HTTP header value", name)
			}
		}
	}
	filter, err := compileProxyFilters(p.Filter, p.ExcludeFilter, p.ExcludeType)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	overrides, err := compileProviderOverrides(p.Override)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	if p.AgeSecretKey != "" && age.VeritySecretKeys(p.AgeSecretKey) != nil {
		return nil, fmt.Errorf("provider %q: invalid age-secret-key", name)
	}

	var nodes []map[string]any
	switch p.Type {
	case "inline":
		nodes = p.Payload
	case "http", "file":
		nodes, err = p.remoteNodes(sourceURL, r)
	default:
		return nil, fmt.Errorf("provider %q: unknown provider type", name)
	}
	if err == nil {
		r.mark(nodes)
		nodes, err = overrides.apply(nodes, p.DialerProxy, filter, r.inherit)
	}
	if err != nil && r.allowFallback && p.Type != "inline" && len(p.Payload) != 0 {
		r.groups = r.groups[:initialGroups]
		r.mark(p.Payload)
		nodes, err = overrides.apply(p.Payload, p.DialerProxy, filter, r.inherit)
	}
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	return nodes, nil
}

func (p Provider) remoteNodes(sourceURL string, r *providerReader) ([]map[string]any, error) {
	location := p.URL
	if p.Type == "file" {
		location = p.Path
	}
	ref, err := url.Parse(location)
	if err != nil || strings.TrimSpace(location) == "" {
		return nil, errors.New("missing or invalid provider location")
	}
	if p.Type == "file" && (ref.IsAbs() || ref.Host != "" || strings.HasPrefix(ref.Path, "/") || strings.Contains(ref.Path, `\`)) {
		return nil, errors.New("file provider requires a path relative to its subscription URL")
	}
	base, err := url.Parse(sourceURL)
	if err != nil {
		return nil, errors.New("invalid subscription URL")
	}
	endpoint := base.ResolveReference(ref)
	if (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.Host == "" {
		return nil, errors.New("provider location must resolve to an HTTP(S) URL")
	}
	return r.load(endpoint, p)
}

func providerContent(data []byte) ([]map[string]any, error) {
	if IsProfile(data) {
		doc, err := decodeProfile(data)
		if err != nil {
			return nil, err
		}
		if doc.Proxies == nil {
			return nil, errors.New("provider document needs a proxies mapping")
		}
		return doc.Proxies, nil
	}
	// Native provider files can also be URI subscriptions. Convert each row
	// independently so one bad link cannot produce a successful partial import.
	text := bytes.TrimSpace(data)
	if !bytes.Contains(text, []byte("://")) {
		clean := strings.Join(strings.Fields(string(text)), "")
		decoded, err := convert.TryDecodeBase64(clean)
		if err != nil {
			return nil, errors.New("expected a proxies mapping or a URI subscription")
		}
		text = decoded
	}
	var nodes []map[string]any
	lineNumber := 0
	for raw := range bytes.SplitSeq(text, []byte{'\n'}) {
		lineNumber++
		line := bytes.TrimSpace(raw)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		row, err := convert.ConvertsV2Ray(line)
		if err != nil || len(row) == 0 {
			return nil, fmt.Errorf("invalid or unsupported provider URI at line %d", lineNumber)
		}
		for _, node := range row {
			// The native URI converter inserts a random User-Agent for WS
			// links. This field isn't present in the URI and would change the
			// node fingerprint on every refresh.
			if ws, ok := node["ws-opts"].(map[string]any); ok {
				headers, _ := ws["headers"].(map[string]any)
				delete(headers, "User-Agent")
			}
			if node["name"] == "" {
				node["name"] = fmt.Sprintf("%v:%v", node["server"], node["port"])
			}
		}
		nodes = append(nodes, row...)
	}
	return nodes, nil
}

type proxyFilter struct {
	include, exclude []*regexp2.Regexp
	excludeTypes     []string
}

func compileProxyFilters(include, exclude, excludeType string) (*proxyFilter, error) {
	compile := func(s string) ([]*regexp2.Regexp, error) {
		if s == "" {
			return nil, nil
		}
		var patterns []*regexp2.Regexp
		for _, fragment := range strings.Split(s, "`") {
			pattern, err := compileProxyRegex(fragment)
			if err != nil {
				return nil, err
			}
			patterns = append(patterns, pattern)
		}
		return patterns, nil
	}
	inc, err := compile(include)
	if err != nil {
		return nil, errors.New("invalid filter expression")
	}
	exc, err := compile(exclude)
	if err != nil {
		return nil, errors.New("invalid exclude-filter expression")
	}
	return &proxyFilter{inc, exc, strings.Split(strings.ToLower(excludeType), "|")}, nil
}

func compileProxyRegex(source string) (*regexp2.Regexp, error) {
	r, err := regexp2.Compile(source, regexp2.None)
	if err == nil {
		r.MatchTimeout = 100 * time.Millisecond
	}
	return r, err
}

func firstMatchingPattern(patterns []*regexp2.Regexp, value string) (int, error) {
	for i, p := range patterns {
		matches, err := p.MatchString(value)
		if err != nil {
			return -1, errors.New("proxy filter exceeded its match timeout")
		}
		if matches {
			return i, nil
		}
	}
	return -1, nil
}

func (f *proxyFilter) match(name, typ string) (bool, error) {
	index, err := f.matchIndex(name, typ)
	return index >= 0, err
}

func (f *proxyFilter) matchIndex(name, typ string) (int, error) {
	if slices.Contains(f.excludeTypes, strings.ToLower(typ)) {
		return -1, nil
	}
	if excluded, err := firstMatchingPattern(f.exclude, name); err != nil || excluded >= 0 {
		return -1, err
	}
	if len(f.include) == 0 {
		return 0, nil
	}
	return firstMatchingPattern(f.include, name)
}

type providerOverrides struct {
	providerFixed
	fields map[string]any `provider:"-"`
	raw    map[string]any `provider:"-"`
	Names  []struct {
		Pattern string `provider:"pattern"`
		Target  string `provider:"target"`
	} `provider:"proxy-name,omitempty"`
	Prefix      string   `provider:"additional-prefix,omitempty"`
	Suffix      string   `provider:"additional-suffix,omitempty"`
	Expressions []string `provider:"override-expr,omitempty"`
}

// Decode the fixed options using the same types as Mihomo before expressions observe them.
type providerFixed struct {
	TFO            *bool   `provider:"tfo,omitempty"`
	MPTCP          *bool   `provider:"mptcp,omitempty"`
	UDP            *bool   `provider:"udp,omitempty"`
	UDPOverTCP     *bool   `provider:"udp-over-tcp,omitempty"`
	Up             *string `provider:"up,omitempty"`
	Down           *string `provider:"down,omitempty"`
	DialerProxy    *string `provider:"dialer-proxy,omitempty"`
	SkipCertVerify *bool   `provider:"skip-cert-verify,omitempty"`
	NameCertVerify *string `provider:"name-cert-verify,omitempty"`
	Interface      *string `provider:"interface-name,omitempty"`
	RoutingMark    *int    `provider:"routing-mark,omitempty"`
	IPVersion      *string `provider:"ip-version,omitempty"`
}

func setProviderField[T any](fields map[string]any, name string, value *T) {
	if value != nil {
		fields[name] = *value
	}
}

func compileProviderOverrides(raw map[string]any) (providerOverrides, error) {
	var out providerOverrides
	// The native decoder and expression interpreter preserve Mihomo's yq
	// subset, numeric semantics and regexp2 replacement syntax.
	if err := providerDecoder.Decode(raw, &out); err != nil {
		return out, errors.New("invalid provider override")
	}
	out.raw = raw
	out.fields = make(map[string]any)
	setProviderField(out.fields, "tfo", out.TFO)
	setProviderField(out.fields, "mptcp", out.MPTCP)
	setProviderField(out.fields, "udp", out.UDP)
	setProviderField(out.fields, "udp-over-tcp", out.UDPOverTCP)
	setProviderField(out.fields, "up", out.Up)
	setProviderField(out.fields, "down", out.Down)
	setProviderField(out.fields, "dialer-proxy", out.DialerProxy)
	setProviderField(out.fields, "skip-cert-verify", out.SkipCertVerify)
	setProviderField(out.fields, "name-cert-verify", out.NameCertVerify)
	setProviderField(out.fields, "interface-name", out.Interface)
	setProviderField(out.fields, "routing-mark", out.RoutingMark)
	setProviderField(out.fields, "ip-version", out.IPVersion)
	return out, nil
}

func (o providerOverrides) apply(nodes []map[string]any, dialer string, filter *proxyFilter, annotate ...func(map[string]any, map[string]any)) ([]map[string]any, error) {
	// A provider tries each include expression in turn. Preserve document order
	// inside each bucket and keep separate nodes even when they share a name.
	buckets := make([][]map[string]any, max(1, len(filter.include)))
	for i, node := range nodes {
		name, _ := node["name"].(string)
		typ, _ := node["type"].(string)
		if name == "" || typ == "" {
			return nil, fmt.Errorf("node %d needs a name and type", i+1)
		}
		index, err := filter.matchIndex(name, typ)
		if err != nil {
			return nil, err
		}
		if index >= 0 {
			buckets[index] = append(buckets[index], node)
		}
	}
	matched := slices.Concat(buckets...)
	if len(matched) == 0 {
		return nil, errors.New("provider contains no matching proxies")
	}
	// Regexp replacements and native expressions can allocate intermediates
	// before returning control to the caller. Run both under the worker limits.
	var result []map[string]any
	var err error
	if len(o.Expressions) != 0 || len(o.Names) != 0 {
		result, err = applyProviderInWorker(matched, o.raw, dialer, MaxDocumentBytes)
	} else {
		err = o.transform(matched, dialer, MaxDocumentBytes, func(proxy map[string]any, _ []byte) error {
			result = append(result, proxy)
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	for _, fn := range annotate {
		for i, node := range result {
			fn(matched[i], node)
		}
	}
	return result, nil
}
