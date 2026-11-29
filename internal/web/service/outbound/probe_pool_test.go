package outbound

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestPoolProbePairsRegionWithObservedAddress(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		v4 := map[string]string{"ip": "198.51.100.9", "loc": "NL"}
		v6 := map[string]string{"ip": "2001:db8::99", "loc": "JP"}
		first, second := v4, v6
		if reverse {
			first, second = second, first
		}
		var trace TestEgressResult
		applyEgressTrace(&trace, first)
		applyEgressTrace(&trace, second)
		country, ipv4, ipv6 := trace.Region()
		if country != "NL" || ipv4 != v4["ip"] || ipv6 != "" || trace.IPv6 != v6["ip"] {
			t.Fatalf("reverse=%v: region=%q v4=%q v6=%q full=%+v", reverse, country, ipv4, ipv6, trace)
		}
	}
	var unpaired TestEgressResult
	applyEgressTrace(&unpaired, map[string]string{"loc": "NL"})
	applyEgressTrace(&unpaired, map[string]string{"ip": "198.51.100.9"})
	if country, _, _ := unpaired.Region(); country != "" {
		t.Fatal("associated an IP and country from different responses")
	}
}

func TestPoolProbeDefersBusyAndCancelledSamples(t *testing.T) {
	const node = `[{"tag":"edge","protocol":"socks","settings":{}}]`
	var tester OutboundService
	if !httpTestSemaphore.TryAcquire(1) {
		t.Fatal("probe runner occupied before test")
	}
	results, err := tester.ProbePoolOutbounds(t.Context(), node, "http://127.0.0.1", "", nil)
	httpTestSemaphore.Release(1)
	if !errors.Is(err, ErrProbeBusy) || len(results) > 0 {
		t.Fatalf("busy runner returned results=%+v, err=%v", results, err)
	}
	withStubProcess(t, func(cfg *xray.Config, _ string) batchProcess { return &stubProcess{cfg: cfg, serveSocks: true} })
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-entered:
			cancel()
		case <-ctx.Done():
		}
	}()
	results, err = tester.ProbePoolOutbounds(ctx, node, srv.URL+"/cdn-cgi/trace", "", nil)
	if !errors.Is(err, context.Canceled) || len(results) > 0 {
		t.Fatalf("cancelled runner returned results=%+v, err=%v", results, err)
	}
}

func TestPoolProbeDefersWhenRunnerCannotStart(t *testing.T) {
	const nodes = `[{"tag":"a","protocol":"socks"},{"tag":"b","protocol":"socks"}]`
	calls := 0
	withStubProcess(t, func(cfg *xray.Config, _ string) batchProcess {
		calls++
		return &stubProcess{cfg: cfg, startErr: os.ErrPermission}
	})
	results, err := (&OutboundService{}).ProbePoolOutbounds(t.Context(), nodes, "http://127.0.0.1", "", nil)
	if !errors.Is(err, os.ErrPermission) || len(results) != 0 || calls != 1 {
		t.Fatalf("runner failure produced results=%v, err=%v, attempts=%d", results, err, calls)
	}
}

// XRAY_E2E_BINARY selects the same real binary as internal/xray's API tests.
// Each fixture resolves the same destination through a different loopback exit.
func TestPoolProbe_XrayE2E(t *testing.T) {
	bin := os.Getenv("XRAY_E2E_BINARY")
	if bin == "" {
		t.Skip("set XRAY_E2E_BINARY to exercise real Xray routes")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XUI_BIN_FOLDER", t.TempDir())
	if err := os.Symlink(bin, xray.GetBinaryPath()); err != nil {
		t.Fatal(err)
	}
	exit := func(tag, ip, country string) map[string]any {
		t.Helper()
		response := fmt.Sprintf("ip=%s\nloc=%s\n", ip, country)
		trace := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/cdn-cgi/trace" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, response)
		}))
		t.Cleanup(trace.Close)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		go serveStubSocks(listener, func(network, address string) (net.Conn, error) {
			if address != "probe.invalid:80" {
				return nil, errors.New("unexpected probe target")
			}
			return net.DialTimeout(network, trace.Listener.Addr().String(), time.Second)
		})
		return map[string]any{"tag": tag, "protocol": "socks", "settings": map[string]any{
			"servers": []map[string]any{{"address": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port}},
		}}
	}
	nodes := mustJSON(t, []map[string]any{exit("europe", "198.51.100.1", "NL"), exit("asia", "203.0.113.2", "JP")})
	results, err := (&OutboundService{}).ProbePoolOutbounds(t.Context(), nodes, "http://probe.invalid/cdn-cgi/trace", nodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("unexpected result count %d", len(results))
	}
	for i, result := range results {
		country, ip, _ := result.Egress.Region()
		wantCountry, wantIP := []string{"NL", "JP"}[i], []string{"198.51.100.1", "203.0.113.2"}[i]
		if !result.Success || result.HTTPStatus != 200 || result.Delay < 1 || country != wantCountry || ip != wantIP {
			t.Fatalf("node %d: %+v, region %q IP %q", i, result, country, ip)
		}
	}
}
