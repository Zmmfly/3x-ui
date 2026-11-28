package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/crypto/nodetoken"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/util/netsafe"
	"github.com/mhsanaei/3x-ui/v3/internal/util/wirecodec"
)

type clientEgressState struct {
	mu      sync.Mutex
	cancel  context.CancelFunc
	active  bool
	digest  [32]byte
	refresh time.Time
	closed  bool
}

type clientEgressProvider interface {
	SyncNodeClientEgress(context.Context, *Remote, *model.Node) error
}

func (r *Remote) syncClientEgress(ctx context.Context) error {
	if p, ok := r.egressResolver.(clientEgressProvider); ok {
		return p.SyncNodeClientEgress(ctx, r, r.node)
	}
	return nil
}

func (r *Remote) SatelliteTag(tag string) string {
	r.mu.RLock()
	alias := r.adoptedAliases[tag]
	r.mu.RUnlock()
	if alias != "" {
		return alias
	}
	return stripNodeInboundTagPrefix(r.node.Id, tag)
}

func (r *Remote) authorizeRequest(req *http.Request) error {
	if r.node.ApiToken == "" {
		if r.node.TlsVerifyMode == "mtls" {
			return nil
		}
		return errors.New("node has no API token configured")
	}
	token, err := nodetoken.Decrypt(r.node.Id, r.node.ApiToken)
	if err != nil {
		return fmt.Errorf("decrypt node token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// SyncClientEgress does nothing for an unbound legacy deployment. A configured
// assignment must reach a capable node before its ordinary inbound/client push.
func (r *Remote) SyncClientEgress(ctx context.Context, p nodeegress.Policy, port int) error {
	return r.SyncCurrentClientEgress(ctx, func() (nodeegress.Policy, int, error) { return p, port, nil })
}

// Serialize derivation with publication so a heartbeat already in flight
// cannot publish an earlier native policy after the editing API acknowledges a new one.
func (r *Remote) SyncCurrentClientEgress(ctx context.Context, resolve func() (nodeegress.Policy, int, error)) error {
	state := &r.clientEgress
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return errors.New("node connection was replaced")
	}
	p, port, err := resolve()
	if err != nil {
		return err
	}
	active := len(p.Routes) > 0
	if !active && !state.active {
		r.mu.RLock()
		known := slices.Contains(r.nodeCaps, wirecodec.CapClientEgress)
		r.mu.RUnlock()
		if !known {
			return nil
		}
	}
	sum, err := json.Marshal(p)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(sum)
	if state.digest == digest && time.Now().Before(state.refresh) {
		return nil
	}
	supported, err := r.nodeSupports(ctx, wirecodec.CapClientEgress)
	if err != nil {
		return err
	}
	if !supported {
		if active {
			return nodeegress.ErrUnsupported
		}
		return nil
	}
	if _, err := r.do(ctx, http.MethodPost, "panel/api/clientEgress/policy", p); err != nil {
		return err
	}
	state.digest = digest
	state.refresh = time.Now().Add(time.Minute)
	if active && !state.active {
		runctx, cancel := context.WithCancel(context.Background())
		state.cancel = cancel
		go nodeegress.Run(runctx, func(ctx context.Context) (io.ReadWriteCloser, error) { return r.openClientEgress(ctx, p.Channel) }, port)
	}
	if !active && state.cancel != nil {
		state.cancel()
		state.cancel = nil
	}
	state.active = active
	return nil
}

func (r *Remote) stopClientEgress() {
	state := &r.clientEgress
	state.mu.Lock()
	defer state.mu.Unlock()
	state.closed = true
	if state.cancel != nil {
		state.cancel()
		state.cancel = nil
	}
}

func (r *Remote) openClientEgress(ctx context.Context, channel string) (io.ReadWriteCloser, error) {
	base, err := r.baseURL()
	if err != nil {
		return nil, err
	}
	ctx = netsafe.ContextWithAllowPrivate(ctx, r.node.AllowPrivateAddress)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"panel/api/clientEgress/stream", nil)
	if err != nil {
		return nil, err
	}
	if err := r.authorizeRequest(req); err != nil {
		return nil, err
	}
	req.Header.Set("Upgrade", nodeegress.Upgrade)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("X-3x-Egress-Channel", channel)
	client, err := r.httpClient()
	if err != nil {
		return nil, err
	}
	// A node must not redirect a data stream, even within the same host.
	directClient := *client
	directClient.Timeout = 0
	directClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Bound waiting for headers, while allowing an accepted data stream to live.
	waitctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(24*time.Second, cancel)
	res, err := directClient.Do(req.WithContext(waitctx))
	timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if res.StatusCode == http.StatusSwitchingProtocols && strings.EqualFold(res.Header.Get("Upgrade"), nodeegress.Upgrade) {
		if conn, ok := res.Body.(io.ReadWriteCloser); ok {
			return &clientEgressStream{ReadWriteCloser: conn, cancel: cancel}, nil
		}
	}
	_ = res.Body.Close()
	cancel()
	if res.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	return nil, fmt.Errorf("node egress upgrade: HTTP %d", res.StatusCode)
}

type clientEgressStream struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
}

func (s *clientEgressStream) Close() error { s.cancel(); return s.ReadWriteCloser.Close() }

// CheckClientEgress refreshes the capability from a live node before the admin
// opts in. A cached advertisement could be stale after a node rollback.
func (r *Remote) CheckClientEgress(ctx context.Context) error {
	if _, err := r.do(ctx, http.MethodGet, "panel/api/server/status", nil); err != nil {
		return err
	}
	ok, err := r.nodeSupports(ctx, wirecodec.CapClientEgress)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s: %w", r.Name(), nodeegress.ErrUnsupported)
	}
	return nil
}
