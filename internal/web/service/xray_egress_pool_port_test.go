package service

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestPoolHandoffSeparatesConcurrentColdPanels(t *testing.T) {
	// Both panel processes render their configs before either Xray has bound
	// the handoff. A shared SO_REUSEPORT listener would mix their credentials.
	if output := os.Getenv("XUI_TEST_POOL_HANDOFF_PORT_FILE"); output != "" {
		port, err := poolHandoffPort(&xray.Config{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(output, []byte(strconv.Itoa(port)), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Cleanup(releasePoolHandoffPort)
	parent, err := poolHandoffPort(&xray.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := poolHandoffPort(&xray.Config{}, nil)
	if err != nil || preview != parent {
		t.Fatalf("same panel cold preview changed port from %d to %d: %v", parent, preview, err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	portFile := filepath.Join(t.TempDir(), "handoff-port")
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestPoolHandoffSeparatesConcurrentColdPanels$")
	child.Env = append(os.Environ(), "XUI_TEST_POOL_HANDOFF_PORT_FILE="+portFile)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("rendering the other panel: %v, %s", err, output)
	}
	raw, err := os.ReadFile(portFile)
	if err != nil {
		t.Fatal(err)
	}
	other, err := strconv.Atoi(string(raw))
	if err != nil || other == parent {
		t.Fatalf("two cold panels selected handoff ports %d and %d: %v", parent, other, err)
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", parent))
	if err != nil {
		t.Fatalf("the panel did not leave TCP handoff %d available for its core: %v", parent, err)
	}
	defer listener.Close()
}

func TestPoolHandoffReservationLifecycle(t *testing.T) {
	setupBulkDB(t)
	t.Cleanup(releasePoolHandoffPort)
	pick := func(cfg *xray.Config) int {
		t.Helper()
		port, err := poolHandoffPort(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		return port
	}
	wantUDPFree := func(port int) {
		t.Helper()
		socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			t.Fatalf("panel kept a reservation for unused port %d: %v", port, err)
		}
		_ = socket.Close()
	}
	cfg := &xray.Config{}
	port := pick(cfg)
	if !poolHandoffReserves(port) {
		t.Fatalf("a private MTProto bridge could claim the pending pool handoff port %d", port)
	}
	type result struct {
		port int
		err  error
	}
	previews := make(chan result, 12)
	for range cap(previews) {
		go func() {
			p, err := poolHandoffPort(cfg, nil)
			previews <- result{p, err}
		}()
	}
	for range cap(previews) {
		r := <-previews
		if r.err != nil || r.port != port {
			t.Fatalf("concurrent cold preview selected %d instead of %d: %v", r.port, port, r.err)
		}
	}

	// A configured inbound can take the original port, including UDP.
	cfg.InboundConfigs = []xray.InboundConfig{{Protocol: "shadowsocks", Port: port}}
	next := pick(cfg)
	if next == port {
		t.Fatalf("pool used the operator's port %d", port)
	}
	wantUDPFree(port)
	// TUIC's public UDP listener is owned by a sidecar and absent from cfg.
	sidecarPort := next
	next, err := poolHandoffPort(cfg, []*model.Inbound{{Enable: true, Protocol: model.TUIC, Port: sidecarPort}})
	if err != nil || next == sidecarPort {
		t.Fatalf("handoff did not move off the sidecar port %d: %d, %v", sidecarPort, next, err)
	}
	wantUDPFree(sidecarPort)
	if err := applyStoredEgressPools(cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	wantUDPFree(next)

	// The panel also frees a cold preview reservation when stopping without a
	// running core, e.g. after an unsuccessful core start.
	next = pick(cfg)
	previous := isManuallyStopped.Load()
	defer isManuallyStopped.Store(previous)
	if err := (&XrayService{}).StopXray(); err != nil && !errors.Is(err, ErrXrayNotRunning) {
		t.Fatal(err)
	}
	wantUDPFree(next)
}
