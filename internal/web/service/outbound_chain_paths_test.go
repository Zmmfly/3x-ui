package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func chainMarker(t *testing.T, marker string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, marker) }))
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

func chainPathTemplate(t *testing.T, native bool) (map[string]any, int, int) {
	t.Helper()
	directPort, poolPort := freeLoopbackPort(t), freeLoopbackPort(t)
	directExitPort, poolExitPort := freeLoopbackPort(t), freeLoopbackPort(t)
	deadPort := freeLoopbackPort(t)
	socks := func(tag string, port int) map[string]any {
		return map[string]any{"tag": tag, "protocol": "socks", "listen": "127.0.0.1", "port": port, "settings": map[string]any{"auth": "noauth"}}
	}
	redirect := func(tag, address string) map[string]any {
		return map[string]any{"tag": tag, "protocol": "freedom", "settings": map[string]any{"redirect": address, "finalRules": []any{map[string]any{"action": "allow", "ip": []string{"127.0.0.0/8"}}}}}
	}
	rule := func(in, out string) map[string]any {
		return map[string]any{"type": "field", "inboundTag": []string{in}, "outboundTag": out}
	}
	memberRule := rule("via-pool", "leaf")
	memberRule["ruleTag"] = "_xui-egress-pool-1-member-0"
	node := map[string]any{"tag": "leaf", "protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": deadPort}}}}
	if native {
		node = map[string]any{"tag": "leaf", "protocol": "mihomo", "settings": map[string]any{"proxy": map[string]any{"name": "fixture-leaf", "type": "socks5", "server": "127.0.0.1", "port": deadPort}}}
	}
	tmpl := map[string]any{
		"log":               map[string]any{"loglevel": "warning"},
		"api":               map[string]any{"tag": "api", "services": []string{"HandlerService"}},
		"inbounds":          []any{map[string]any{"tag": "api", "protocol": "tunnel", "listen": "127.0.0.1", "port": freeLoopbackPort(t), "settings": map[string]any{"address": "127.0.0.1"}}, socks("direct-client", directPort), socks("via-pool", poolPort), socks("direct-exit", directExitPort), socks("pool-exit", poolExitPort)},
		"outbounds":         []any{blockedChainNode("default-drop"), node, redirect("member-hop", fmt.Sprintf("127.0.0.1:%d", directExitPort)), redirect("pool-hop", fmt.Sprintf("127.0.0.1:%d", poolExitPort)), redirect("member-marker", chainMarker(t, "direct-member")), redirect("pool-marker", chainMarker(t, "scoped-member")), blockedChainNode("xui-pool-1")},
		"routing":           map[string]any{"rules": []any{memberRule, rule("direct-client", "leaf"), rule("direct-exit", "member-marker"), rule("pool-exit", "pool-marker")}},
		"xuiOutboundChains": map[string]string{"out:leaf": "out:member-hop", "out:xui-pool-1": "out:pool-hop"},
	}
	return tmpl, directPort, poolPort
}

func chainPathConfig(t *testing.T, native bool) (*xray.Config, int, int) {
	t.Helper()
	tmpl, directPort, poolPort := chainPathTemplate(t, native)
	raw := mustJSON(t, tmpl)
	var cfg xray.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := applyOutboundChains(&cfg, string(raw), nil, map[string][]string{"xui-pool-1": {"leaf"}}); err != nil {
		t.Fatal(err)
	}
	return &cfg, directPort, poolPort
}

func assertChainPath(t *testing.T, port int, want string) {
	t.Helper()
	proxy, _ := url.Parse(fmt.Sprintf("socks5h://127.0.0.1:%d", port))
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	var res *http.Response
	var err error
	// Mihomo can open the listeners just before its initial routing configuration becomes active.
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, err = client.Get("http://127.0.0.1:1")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil || string(got) != want {
		t.Fatalf("chain returned %q, want %q; %v", got, want, err)
	}
}

func TestPoolUpstreamTraversesScopedMemberOnly(t *testing.T) {
	ports := newChainTestPorts(t)
	memberPort, poolPort, exit := ports.port(t), ports.port(t), ports.port(t)
	member, pool := startPoolPeer(t, 'M'), startPoolPeer(t, 'P')
	// Both paths reach the same SOCKS server. Its routing distinguishes the
	// original member's sendThrough=origin from the pool's chosen upstream.
	template := fmt.Sprintf(`{
		"log":{"loglevel":"warning"},
		"inbounds":[
			{"listen":"127.0.0.2","tag":"member","protocol":"tunnel","port":%d,"settings":{"network":"tcp,udp","address":"127.0.0.1","port":1}},
			{"listen":"127.0.0.2","tag":"pool","protocol":"tunnel","port":%d,"settings":{"network":"tcp,udp","address":"127.0.0.1","port":1}},
			{"listen":"127.0.0.1","tag":"exit","protocol":"socks","port":%d,"settings":{"udp":true,"ip":"127.0.0.1"}}
		],
		"outbounds":[
			{"tag":"drop","protocol":"blackhole"},
			{"tag":"leaf","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":%d}]}},
			{"tag":"member-hop","protocol":"freedom","sendThrough":"origin"},
			{"tag":"pool-hop","protocol":"freedom","sendThrough":"127.0.0.3"},
			{"tag":"member-marker","protocol":"freedom","settings":{"redirect":%q}},
			{"tag":"pool-marker","protocol":"freedom","settings":{"redirect":%q}},
			{"tag":"xui-pool-1","protocol":"blackhole"}
		],
		"routing":{"rules":[
			{"inboundTag":["member"],"outboundTag":"leaf"},
			{"inboundTag":["pool"],"ruleTag":"_xui-egress-pool-1-member-0","outboundTag":"leaf"},
			{"inboundTag":["exit"],"source":["127.0.0.2/32"],"outboundTag":"member-marker"},
			{"inboundTag":["exit"],"source":["127.0.0.3/32"],"outboundTag":"pool-marker"}
		]},
		"xuiOutboundChains":{"out:leaf":"out:member-hop","out:xui-pool-1":"out:pool-hop"}
	}`, memberPort, poolPort, exit, exit, member.addr, pool.addr)
	var cfg xray.Config
	if err := json.Unmarshal([]byte(template), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := applyOutboundChains(&cfg, template, nil, map[string][]string{"xui-pool-1": {"leaf"}}); err != nil {
		t.Fatal(err)
	}
	addr := func(port int) string { return fmt.Sprintf("127.0.0.2:%d", port) }
	ports.startCore(t, &cfg, addr(memberPort))
	for _, network := range []string{"tcp4", "udp4"} {
		for _, path := range []struct {
			port int
			want byte
		}{{memberPort, 'M'}, {poolPort, 'P'}} {
			if got, err := poolRequest(network, addr(path.port), 3*time.Second); err != nil || got != path.want {
				t.Fatalf("%s path from %s returned %q, want %q: %v", network, addr(path.port), got, path.want, err)
			}
		}
	}
}

func TestMihomoChainCallbacksReachSeparateXrayParents(t *testing.T) {
	bin := os.Getenv("XUI_MIHOMO_BIN")
	if bin == "" {
		t.Skip("set XUI_MIHOMO_BIN to run real Mihomo chain handshakes")
	}
	cfg, _, _ := chainPathConfig(t, true)
	// This test runs each native adapter at a SOCKS listener so the handshake actually crosses into Xray at its generated SS2022 callback.
	var proxies, listeners, coreNodes []any
	ports := map[string]int{}
	udpPorts := map[string]int{}
	nodes, err := decodeChainNodes(cfg.OutboundConfigs)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if node["protocol"] != "mihomo" {
			coreNodes = append(coreNodes, node)
			if node["tag"] == "member-hop" || node["tag"] == "pool-hop" {
				marker := "direct-member"
				if node["tag"] == "pool-hop" {
					marker = "scoped-member"
				}
				settings := node["settings"].(map[string]any)
				startChainUDPMarker(t, settings["redirect"].(string), marker)
			}
			continue
		}
		tag := node["tag"].(string)
		settings := node["settings"].(map[string]any)
		adapter := settings["upstreamProxy"].(map[string]any)
		proxy := settings["proxy"].(map[string]any)
		proxy["dialer-proxy"] = adapter["name"]
		port := freeLoopbackPort(t)
		ports[tag] = port
		proxies = append(proxies, adapter, proxy)
		listeners = append(listeners, map[string]any{"name": "listener-" + tag, "type": "socks", "listen": "127.0.0.1", "port": port, "proxy": proxy["name"]})
		udpPort := freeLoopbackPort(t)
		udpPorts[tag] = udpPort
		listeners = append(listeners, map[string]any{"name": "udp-" + tag, "type": "tunnel", "network": []string{"udp"}, "target": "127.0.0.1:1", "listen": "127.0.0.1", "port": udpPort, "proxy": adapter["name"]})
		coreNodes = append(coreNodes, blockedChainNode(tag))
	}
	cfg.OutboundConfigs = mustJSON(t, coreNodes)
	startIsolationInstance(t, cfg)
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, mustJSON(t, map[string]any{"log-level": "warning", "mode": "rule", "proxies": proxies, "listeners": listeners, "rules": []string{"MATCH,REJECT"}}), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bin, "-d", dir, "-f", config)
	logPath := filepath.Join(dir, "mihomo.log")
	logfile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logfile, logfile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logfile.Close()
		if t.Failed() {
			logs, _ := os.ReadFile(logPath)
			t.Logf("Mihomo: %s", logs)
		}
	})
	for tag, port := range ports {
		deadline := time.Now().Add(3 * time.Second)
		for {
			c, e := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 50*time.Millisecond)
			if e == nil {
				c.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Mihomo listener %s didn't start: %v", tag, e)
			}
			time.Sleep(20 * time.Millisecond)
		}
		want := "direct-member"
		if _, clone := OutboundPoolMemberOrigin(tag); clone {
			want = "scoped-member"
		}
		assertChainPath(t, port, want)
		assertChainUDP(t, udpPorts[tag], want)
	}
	if len(ports) != 2 {
		t.Fatalf("wanted member and scoped member, got %d", len(ports))
	}
}

func startChainUDPMarker(t *testing.T, address, marker string) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 64)
		for {
			_, client, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo([]byte(marker), client)
		}
	}()
}

func assertChainUDP(t *testing.T, port int, want string) {
	t.Helper()
	conn, err := net.Dial("udp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("marker")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != want {
		t.Fatalf("UDP chain returned %q, want %q: %v", buf[:n], want, err)
	}
}
