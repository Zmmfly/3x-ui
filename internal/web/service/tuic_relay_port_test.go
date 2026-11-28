package service

import (
	"net"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/tuic"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestTuicRelayKeepsItsAlternatePortAcrossPreviewsAndNewInbounds(t *testing.T) {
	const id = 980793
	tuic.RetainSOCKSPorts(nil)
	t.Cleanup(func() { tuic.RetainSOCKSPorts(nil) })
	address := func(port int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port} }
	first := tuic.Instance{Id: id, Tag: "one", Port: 17000}
	render := func(preview bool, instances ...tuic.Instance) *xray.Config {
		t.Helper()
		cfg := &xray.Config{}
		if err := injectTuicRelayWithPorts(cfg, instances, make(map[int]bool), preview); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	preferred := tuic.PreferredSOCKSPort(id)
	render(true, first)
	// A cold preview must leave the port free. Holding it now simulates
	// another panel that is starting its own core on the preferred port.
	blocker, err := net.ListenUDP("udp4", address(preferred))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Close() })
	port := render(false, first).InboundConfigs[0].Port
	if port == preferred || tuic.SOCKSPortForInbound(id) != port {
		t.Fatalf("relay port %d did not move off the reserved port %d", port, preferred)
	}
	// A newly configured row now prefers the already running alternate.
	nextID := id + port - preferred
	if nextID == id || tuic.PreferredSOCKSPort(nextID) != port {
		t.Fatalf("test could not create a second inbound preferring port %d", port)
	}
	second := tuic.Instance{Id: nextID, Tag: "two", Port: 17001}
	for _, preview := range []bool{true, false, true} {
		cfg := render(preview, second, first)
		if cfg.InboundConfigs[1].Port != port || cfg.InboundConfigs[0].Port == port {
			t.Fatalf("preview=%v displaced the live relay: %d, %d", preview, cfg.InboundConfigs[0].Port, cfg.InboundConfigs[1].Port)
		}
	}
	secondPort := tuic.SOCKSPortForInbound(second.Id)
	tuic.RetainSOCKSPorts(map[int]bool{id: true})
	released, err := net.ListenUDP("udp4", address(secondPort))
	if err != nil {
		t.Fatalf("retired relay did not release %d: %v", secondPort, err)
	}
	_ = released.Close()
	if l, err := net.ListenUDP("udp4", address(port)); err == nil {
		_ = l.Close()
		t.Fatalf("running relay lost its reservation for %d", port)
	}
	if err := injectTuicRelayWithPorts(&xray.Config{}, []tuic.Instance{first}, map[int]bool{port: true}, false); err == nil {
		t.Fatal("accepted a public listener taking the running private port")
	}
	if port != tuic.SOCKSPortForInbound(id) {
		t.Fatal("a rejected candidate changed the running relay's port")
	}
}
