package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func awgChainTestConfig(t *testing.T, outbounds []any, entry int, managedTarget string) *xray.Config {
	t.Helper()
	target := "awg"
	if managedTarget != "" {
		target = managedTarget
	}
	template := map[string]any{
		"api":    map[string]any{"tag": "api", "services": []string{"HandlerService", "StatsService", "RoutingService"}},
		"policy": map[string]any{},
		"stats":  map[string]any{},
		"log":    map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"tag": "test", "protocol": "tunnel", "port": entry, "listen": "127.0.0.1",
			"settings": map[string]any{"allowedNetwork": "udp", "rewriteAddress": "10.204.9.9", "rewritePort": 5931},
		}},
		"outbounds": outbounds,
		"routing":   map[string]any{"rules": []any{map[string]any{"inboundTag": []string{"test"}, "outboundTag": target}}},
	}
	if managedTarget != "" {
		dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
		if target == "xui-pool-1" {
			db := database.GetDB()
			if err := db.Create(&model.OutboundPool{Id: 1, Name: "Test pool", Members: []string{"awg"}}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.OutboundHealth{Tag: "awg", Healthy: true, Stability: 1, CheckedAt: 1}).Error; err != nil {
				t.Fatal(err)
			}
		}
		template["xuiOutboundChains"] = map[string]string{"out:" + target: "out:parent"}
	}
	raw, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	if managedTarget != "" {
		if err := (&SettingService{}).saveSetting("xrayTemplateConfig", string(raw)); err != nil {
			t.Fatal(err)
		}
		cfg, err := (&XrayService{}).GetXrayConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	var cfg xray.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return &cfg
}

func awgTestOutbound(tag, parent string, settings amneziawg.OutboundSettings) map[string]any {
	node := map[string]any{"tag": tag, "protocol": "amneziawg", "settings": settings}
	if parent != "" {
		node["streamSettings"] = map[string]any{"sockopt": map[string]any{"dialerProxy": parent}}
	}
	return node
}

func awgTestDevices(t *testing.T, cfg *xray.Config) []amneziawg.OutboundInstance {
	t.Helper()
	var devices []amneziawg.OutboundInstance
	if err := json.Unmarshal(cfg.AmneziaWGOutbounds, &devices); err != nil {
		t.Fatal(err)
	}
	return devices
}

func TestAWGPeerChainIsolatesOriginalAndPoolClone(t *testing.T) {
	const endpoint = "peer.example:51989"
	settings := amneziawg.OutboundSettings{
		SecretKey: "key", Address: []string{"10.204.0.2/32"}, ListenPort: 55555,
		Peers: []amneziawg.OutboundSettingsPeer{{PublicKey: "peer", Endpoint: endpoint, AllowedIPs: []string{"0.0.0.0/0"}}},
	}
	nodes := []any{
		map[string]any{"tag": "parent", "protocol": "freedom"},
		awgTestOutbound("original", "", settings), awgTestOutbound("pool-member", "parent", settings),
	}
	cfg := awgChainTestConfig(t, nodes, freeLoopbackPort(t), "")
	if err := transformAmneziaWGOutbounds(cfg); err != nil {
		t.Fatal(err)
	}
	devices := awgTestDevices(t, cfg)
	if len(devices) != 2 || devices[0].Tag != "original" || devices[0].Peers[0].Endpoint != endpoint ||
		devices[0].PeerRelay || devices[0].ListenPort != 55555 {
		t.Fatal("unconfigured original changed when its clone received a parent")
	}
	if !devices[1].PeerRelay || devices[1].Tag == "pool-member" || devices[1].ListenPort != 0 || len(cfg.InboundConfigs) != 2 {
		t.Fatal("scoped device did not receive a separate loopback transport")
	}
	peerIn := cfg.InboundConfigs[1]
	if devices[1].Peers[0].Endpoint != fmt.Sprintf("127.0.0.1:%d", peerIn.Port) ||
		!bytes.Contains(peerIn.Settings, []byte(`"rewriteAddress":"peer.example"`)) ||
		!bytes.Contains(peerIn.Settings, []byte(`"rewritePort":51989`)) {
		t.Fatal("peer hostname was not passed to the fixed-destination tunnel")
	}
	if bytes.Contains(cfg.OutboundConfigs, []byte("dialerProxy")) || !bytes.Contains(cfg.OutboundConfigs, []byte(devices[1].Tag)) {
		t.Fatal("SOCKS handler did not address the isolated local device")
	}
	before := *cfg
	before.AmneziaWGOutbounds = nil
	if before.Equals(cfg) {
		t.Fatal("device-only changes must publish a new active snapshot")
	}
	serialized, err := json.Marshal(cfg)
	if err != nil || bytes.Contains(serialized, []byte(`"secretKey"`)) || bytes.Contains(serialized, []byte(`"PrivateKey"`)) {
		t.Fatal("embedded device credentials appeared in the Xray config")
	}
	cfg = awgChainTestConfig(t, nodes[1:], freeLoopbackPort(t), "")
	if err := transformAmneziaWGOutbounds(cfg); err == nil {
		t.Fatal("missing parent was accepted")
	}
}

func awgTestUDPSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// The advertised peer is a capture socket with no AWG device. Only the
// selected Xray parent rewrites that destination to the actual server.
func TestAWGPeerChainThroughXray_E2E(t *testing.T) {
	for _, target := range []string{"awg", "xui-pool-1"} {
		t.Run(target, func(t *testing.T) { testAWGPeerPath(t, target) })
	}
}

func testAWGPeerPath(t *testing.T, target string) {
	t.Helper()
	bin := os.Getenv("XRAY_E2E_BINARY")
	if bin == "" {
		t.Skip("set XRAY_E2E_BINARY to exercise the real UDP peer path")
	}
	dir := t.TempDir()
	t.Setenv("XUI_BIN_FOLDER", dir)
	if err := os.Symlink(bin, xray.GetBinaryPath()); err != nil {
		t.Fatal(err)
	}
	clientPriv, clientPub, err := wgKeypairForTest()
	if err != nil {
		t.Fatal(err)
	}
	serverPriv, serverPub, err := wgKeypairForTest()
	if err != nil {
		t.Fatal(err)
	}
	actual := awgTestUDPSocket(t)
	serverPort := actual.LocalAddr().(*net.UDPAddr).Port
	_ = actual.Close()
	obfuscation := amneziawg.Obfuscation31{Jc: 2, Jmin: 40, Jmax: 70, S1: 20, S2: 30}
	server, err := amneziawgnet.NewDevice(amneziawg.Instance{
		Id: 1, InterfaceName: "awg-chain-test", Listen: "127.0.0.1", ListenPort: serverPort,
		PrivateKey: serverPriv, PublicKey: serverPub, Address: []string{"10.204.0.1/24"}, MTU: 1420, Obfuscation: obfuscation,
		Peers: []amneziawg.Peer{{PublicKey: clientPub, AllowedIPs: []string{"10.204.0.2/32"}}},
	}, amneziawgnet.DeviceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	amneziawgnet.AttachUDPHandler(server.Stack, func(src, dst netip.AddrPort, payload []byte) {
		_ = amneziawgnet.WriteUDPReply(server.Stack, dst, src, append([]byte("peer:"), payload...))
	})
	decoy := awgTestUDPSocket(t)
	entry := awgTestUDPSocket(t)
	port := entry.LocalAddr().(*net.UDPAddr).Port
	_ = entry.Close()
	cfg := awgChainTestConfig(t, []any{
		map[string]any{"protocol": "blackhole", "tag": "deny"},
		map[string]any{"protocol": "freedom", "tag": "parent", "settings": map[string]any{
			"redirect": fmt.Sprintf("127.0.0.1:%d", serverPort), "finalRules": []any{map[string]any{"action": "allow", "ip": []string{"127.0.0.0/8"}}},
		}},
		awgTestOutbound("awg", "", amneziawg.OutboundSettings{
			SecretKey: clientPriv, Address: []string{"10.204.0.2/32"}, MTU: 1420,
			Jc: obfuscation.Jc, Jmin: obfuscation.Jmin, Jmax: obfuscation.Jmax, S1: obfuscation.S1, S2: obfuscation.S2,
			Peers: []amneziawg.OutboundSettingsPeer{{PublicKey: serverPub, Endpoint: decoy.LocalAddr().String(), AllowedIPs: []string{"10.204.0.0/16"}}},
		}),
	}, port, target)
	proc := xray.NewTestProcess(cfg, filepath.Join(dir, "config.json"))
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Stop() })
	manager := amneziawgnet.GetOutboundManager()
	var desired []amneziawgnet.OutboundDesired
	for _, dev := range awgTestDevices(t, cfg) {
		desired = append(desired, amneziawgnet.OutboundDesired{Instance: dev})
	}
	manager.Reconcile(desired)
	t.Cleanup(manager.StopAll)
	local := awgTestUDPSocket(t)
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	buf := make([]byte, 2048)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if !proc.IsRunning() {
			t.Fatalf("test core exited: %s", proc.GetResult())
		}
		if _, err := local.WriteToUDP([]byte("from-client"), dst); err != nil {
			t.Fatal(err)
		}
		_ = local.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _, err := local.ReadFromUDP(buf)
		if err == nil && string(buf[:n]) == "peer:from-client" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no UDP echo through the selected parent: %v; core: %s", err, proc.GetResult())
		}
	}
	_ = decoy.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, _, err := decoy.ReadFromUDP(buf); err == nil {
		t.Fatal("an outer datagram bypassed the parent and reached the configured peer directly")
	}
	stats, err := server.IpcGet()
	if err != nil || !strings.Contains(stats, "last_handshake_time_sec=") || strings.Contains(stats, "last_handshake_time_sec=0\n") {
		t.Fatal("remote AWG peer did not record a real handshake")
	}
}
