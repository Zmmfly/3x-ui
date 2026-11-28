package mihomo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/config"
	"github.com/mhsanaei/3x-ui/v3/internal/util/childproc"
)

const startupTimeout = 20 * time.Second

func binaryPath() (string, error) {
	path := os.Getenv("XUI_MIHOMO_BIN")
	if path == "" {
		name := "mihomo"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path = filepath.Join(config.GetBinFolderPath(), name)
	}
	return filepath.Abs(path)
}

func privateConfig(document []byte) (string, error) {
	dir, err := os.MkdirTemp("", "3x-ui-mihomo-")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), document, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func command(ctx context.Context, dir, stateRoot string, restrictCommands bool, args ...string) (*exec.Cmd, error) {
	bin, err := binaryPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"-d", dir, "-f", filepath.Join(dir, "config.yaml")}, args...)...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	// In particular do not inherit upstream CLI overrides, SAFE_PATHS, hooks,
	// or the panel's API tokens and database credentials.
	cmd.Env = []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "TEMP", "TMP", "TMPDIR", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if key == "PATH" && restrictCommands {
			continue
		}
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	if restrictCommands {
		// The FakeTCP client can forward with CAP_NET_RAW alone. Its optional
		// iptables helpers must never change a panel host's firewall, even if
		// the panel itself has NET_ADMIN for other features. Only the fixed
		// readiness hook needs an external program.
		binDir := filepath.Join(dir, "bin")
		if err := os.Mkdir(binDir, 0o700); err != nil {
			return nil, err
		}
		if err := os.Symlink("/bin/sh", filepath.Join(binDir, "sh")); err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, "PATH="+binDir)
	}
	if stateRoot != "" {
		// This root and every path used inside it are generated locally.
		cmd.Env = append(cmd.Env, "SAFE_PATHS="+stateRoot)
	}
	prepareChild(cmd)
	return cmd, nil
}

// Native parser diagnostics may contain credentials or an entire outbound.
// Preserve only a useful location and a safe type name.
var diagnostic = regexp.MustCompile(`(?i)proxy(?: group)? ?\[?\d+\]?|unsupport(?:ed)? proxy type: [\w.-]+`)

type startLog struct {
	needle    string
	bindError string
	status    chan bool
	tail      string
	context   string
}

func (l *startLog) Write(b []byte) (int, error) {
	if l.status == nil && l.needle != "" {
		return len(b), nil
	}
	text := l.tail + string(b)
	if l.status != nil {
		ready := strings.Contains(text, l.needle)
		if ready || (l.bindError != "" && strings.Contains(text, l.bindError)) {
			l.status <- ready
			l.status = nil
			return len(b), nil
		}
	}
	if match := diagnostic.FindAllString(text, 2); len(match) > 0 {
		l.context = " (" + strings.Join(match, ", ") + ")"
	}
	const keep = 200
	if len(text) > keep {
		text = text[len(text)-keep:]
	}
	l.tail = text
	return len(b), nil
}

func validateDocument(document []byte) error {
	dir, err := privateConfig(document)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()
	cmd, err := command(ctx, dir, "", false, "-t")
	if err != nil {
		return err
	}
	log := &startLog{}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Mihomo config check%s: %w", log.context, err)
	}
	return nil
}

type process struct {
	cmd  *exec.Cmd
	plan *Plan
	done chan struct{}
	err  error // written before done closes
}

func start(plan *Plan) (*process, error) {
	document, stateRoot, err := plan.runtimeState()
	if err != nil {
		return nil, err
	}
	dir, err := privateConfig(document)
	if err != nil {
		return nil, err
	}
	// The core binds listeners while its tunnel is still suspended. Its
	// post-up hook runs after the dispatcher and providers are ready. Both
	// platform shells implement this literal in the child's private cwd.
	cmd, err := command(context.Background(), dir, stateRoot, plan.restrictCommands, "-post-up", "echo ready > bridge.ready")
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	// Mihomo can stay running after a failed bind. Its listener logs success
	// only after binding both sockets. The random listener name ties that
	// acknowledgement to this instance and cannot occur in the remote input.
	status := make(chan bool, 1)
	log := &startLog{needle: plan.readyText, bindError: plan.bindErrorText, status: status}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("start Mihomo: %w", err)
	}
	childproc.Attach(cmd)
	p := &process{cmd: cmd, plan: plan, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		_ = os.RemoveAll(dir)
		close(p.done)
	}()
	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()
	poll := time.NewTicker(15 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case ready := <-status:
			if !ready {
				p.stop()
				return nil, fmt.Errorf("Mihomo could not bind its loopback listener on port %d", plan.port)
			}
			status = nil
		case <-poll.C:
			if status != nil {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, "bridge.ready")); err == nil {
				// The child has loaded the credentials. A hard kill of the parent
				// should not leave a plaintext copy behind in the temp directory.
				_ = os.Remove(filepath.Join(dir, "config.yaml"))
				return p, nil
			}
		case <-p.done:
			return nil, fmt.Errorf("Mihomo exited before its loopback listener was ready%s: %w", log.context, errors.Join(io.ErrUnexpectedEOF, p.err))
		case <-timer.C:
			p.stop()
			return nil, fmt.Errorf("Mihomo loopback listener did not start on port %d%s", plan.port, log.context)
		}
	}
}

func (p *process) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *process) stop() {
	if p == nil || !p.alive() {
		return
	}
	if err := p.cmd.Process.Signal(os.Interrupt); err == nil {
		select {
		case <-p.done:
			return
		case <-time.After(2 * time.Second):
		}
	}
	_ = p.cmd.Process.Kill()
	<-p.done
}
