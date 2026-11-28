package nodee2e

import (
	"context"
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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/tuic"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Two panels and their independent cores. Only the master knows how to dial
// the authenticated VLESS member of its pool. The satellite's normal freedom
// exit uses a third source IP so direct fallback is observable at the target.
func TestManagedNodeClientEgress(t *testing.T) {
	bin := panelBinary(t)
	t.Run("template", func(t *testing.T) { exerciseManagedNodeClientEgress(t, bin, false, socksPeer) })
	t.Run("clash", func(t *testing.T) {
		if os.Getenv("XUI_MIHOMO_BIN") == "" {
			t.Skip("set XUI_MIHOMO_BIN to the packaged Mihomo")
		}
		exerciseManagedNodeClientEgress(t, bin, true, socksPeer)
	})
}

type managedPeerMode int

const (
	socksPeer managedPeerMode = iota
	embeddedPeer
	kernelPeer
)

func exerciseManagedNodeClientEgress(t *testing.T, bin string, clash bool, mode managedPeerMode) {
	core := os.Getenv("XRAY_E2E_BINARY")
	if core == "" {
		t.Skip("set XRAY_E2E_BINARY or run make node-e2e")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		t.Fatal(err)
	}
	echo := nodeEgressEcho(t)
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ip=192.0.2.2\nloc=JP\n") }))
	t.Cleanup(probe.Close)
	memberPort := freePort(t)
	memberID := newUUID("private-member")
	targets := []string{"127.0.0.1/32"}
	if mode == kernelPeer {
		targets = append(targets, "10.57.0.1/32")
	}
	freedom := func(tag, source string) map[string]any {
		settings := map[string]any{"finalRules": []any{
			map[string]any{"action": "allow", "ip": targets}, map[string]any{"action": "block"},
		}}
		if mode == embeddedPeer {
			// The client has its own loopback inside the tunnel, so expose the
			// fixture on a TEST-NET address while preserving each target port.
			settings["redirect"] = "127.0.0.1:0"
		}
		return map[string]any{"protocol": "freedom", "tag": tag, "sendThrough": source, "settings": settings}
	}
	upstream := map[string]any{
		"inbounds":  []any{map[string]any{"listen": "127.0.0.1", "port": memberPort, "protocol": "vless", "settings": map[string]any{"decryption": "none", "clients": []any{map[string]string{"id": memberID}}}}},
		"outbounds": []any{freedom("private-member", "127.0.0.2")},
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "upstream.json")
	raw, _ := json.Marshal(upstream)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(core, "run", "-config", cfgPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	makePanel := func(name, def string, exits ...any) *panel {
		template := map[string]any{
			"api":       map[string]any{"tag": "api", "services": []string{"HandlerService", "StatsService", "RoutingService"}},
			"inbounds":  []any{map[string]any{"tag": "api", "listen": "127.0.0.1", "port": freePort(t), "protocol": "tunnel", "settings": map[string]any{"rewriteAddress": "127.0.0.1"}}},
			"outbounds": exits, "routing": map[string]any{"rules": []any{map[string]any{"type": "field", "inboundTag": []string{"api"}, "outboundTag": "api"}}}, "stats": map[string]any{},
		}
		raw, _ := json.Marshal(template)
		p := newPanel(t, bin, name, model.Setting{Key: "xrayTemplateConfig", Value: string(raw)}, model.Setting{Key: "defaultOutboundTag", Value: def}, model.Setting{Key: "xrayOutboundTestUrl", Value: probe.URL + "/cdn-cgi/trace"},
			model.Setting{Key: "webListen", Value: "127.0.0.1"}, model.Setting{Key: "subListen", Value: "127.0.0.1"})
		if err := os.Symlink(core, filepath.Join(p.dir, "bin", xray.GetBinaryName())); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if p.cmd != nil {
				_, _ = p.try(http.MethodPost, "/panel/api/server/stopXrayService", nil)
			}
		})
		return p
	}
	node := makePanel("satellite", "", freedom("direct", "127.0.0.9"), freedom("master-default", "127.0.0.9"))
	memberTag := "private-upstream"
	exits := []any{freedom("master-default", "127.0.0.3")}
	if !clash {
		exits = append(exits, map[string]any{"tag": memberTag, "protocol": "vless", "settings": map[string]any{"address": "127.0.0.1", "port": memberPort, "id": memberID, "encryption": "none"}})
	}
	defaultTag := "master-default"
	if mode == kernelPeer {
		defaultTag = ""
	}
	master := makePanel("master", defaultTag, exits...)
	token := node.mintToken("managed", "node-sync")
	node.start()
	master.start()
	if clash {
		memberTag = importManagedClashMember(t, master, memberPort, memberID)
	}
	var pool struct{ Tag string }
	raw = master.call(http.MethodPost, "/panel/api/xray/outbound-pools", map[string]any{"name": "Master pool", "members": []string{memberTag}})
	if err := json.Unmarshal(raw, &pool); err != nil || pool.Tag == "" {
		t.Fatalf("create master pool: %s, %v", raw, err)
	}
	master.call(http.MethodPost, "/panel/api/xray/outbound-pools/policy", map[string]any{"probeInterval": 5, "autoRegion": false, "subscriptionIds": []int{}})
	var nodeID struct{ Id int }
	raw = master.call(http.MethodPost, "/panel/api/nodes/add", map[string]any{"name": "satellite", "scheme": "http", "address": "127.0.0.1", "port": node.port, "basePath": "/", "apiToken": token, "enable": true, "allowPrivateAddress": true})
	if err := json.Unmarshal(raw, &nodeID); err != nil || nodeID.Id == 0 {
		t.Fatal("node registration failed", err)
	}
	if mode == embeddedPeer {
		exerciseAmneziaRelayIsolation(t, master, node, nodeID.Id, pool.Tag, echo)
		return
	}
	if mode == kernelPeer {
		exerciseKernelPeerPolicy(t, master, node, nodeID.Id, pool.Tag)
		return
	}
	port := freePort(t)
	accounts := []map[string]any{{"email": "alice", "password": "alice-pass", "enable": true, "outboundTag": pool.Tag}, {"email": "bob", "password": "bob-pass", "enable": true}}
	ibSettings, _ := json.Marshal(map[string]any{"clients": accounts, "udp": true, "ip": "127.0.0.1"})
	master.call(http.MethodPost, "/panel/api/inbounds/add", map[string]any{"nodeId": nodeID.Id, "remark": "remote egress", "listen": "127.0.0.1", "port": port, "protocol": "socks5", "enable": true, "settings": string(ibSettings), "streamSettings": tcpStream, "sniffing": "{}"})
	want := func(user, source string) {
		t.Helper()
		for _, network := range []string{"tcp", "udp"} {
			eventually(t, 55*time.Second, user+" "+network+" reaches "+source, func() (bool, string) {
				got, err := nodeEgressExchange(port, echo, user, network)
				return got == source && err == nil, fmt.Sprintf("source=%q err=%v", got, err)
			})
		}
	}
	want("alice", "127.0.0.2")
	want("bob", "127.0.0.3")
	satCfg, err := os.ReadFile(filepath.Join(node.dir, "bin", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(satCfg), memberID) {
		t.Fatal("master-only upstream credential reached satellite")
	}
	master.call(http.MethodPost, "/panel/api/clients/update/alice", map[string]any{"outboundTag": "master-default"})
	want("alice", "127.0.0.3")
	master.call(http.MethodPost, "/panel/api/clients/update/alice", map[string]any{"outboundTag": pool.Tag})
	want("alice", "127.0.0.2")
	// Keep the node fully alive with a functioning, independently marked direct
	// exit. Stop only the master, then restart the satellite with its own DB.
	master.call(http.MethodPost, "/panel/api/server/stopXrayService", nil)
	master.stop()
	failClosed := func() {
		t.Helper()
		for _, network := range []string{"tcp", "udp"} {
			if source, err := nodeEgressExchange(port, echo, "alice", network); err == nil {
				t.Fatalf("offline master: %s escaped via %s", network, source)
			}
		}
	}
	failClosed()
	node.call(http.MethodPost, "/panel/api/server/stopXrayService", nil)
	node.stop()
	node.start()
	eventually(t, 30*time.Second, "satellite listener is back", func() (bool, string) {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
		if c != nil {
			_ = c.Close()
		}
		return err == nil, fmt.Sprint(err)
	})
	failClosed()
	master.start()
	want("alice", "127.0.0.2")
	want("bob", "127.0.0.3")
}

func importManagedClashMember(t *testing.T, master *panel, port int, id string) string {
	t.Helper()
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "proxies:\n  - {name: Private upstream, type: vless, server: 127.0.0.1, port: %d, uuid: %s, network: tcp, udp: true}\n", port, id)
	}))
	t.Cleanup(feed.Close)
	const subscriptions = "/panel/api/xray/outbound-subs"
	sub := egressJSON[struct{ Id int }](t, egressForm(t, master, subscriptions, url.Values{"url": {feed.URL}, "remark": {"Remote native fixture"}, "tagPrefix": {"fixture"}, "allowPrivate": {"true"}}))
	nodes := egressJSON[[]struct{ Tag, Protocol string }](t, master.call(http.MethodPost, fmt.Sprintf("%s/%d/refresh", subscriptions, sub.Id), nil))
	if len(nodes) != 1 || nodes[0].Protocol != "mihomo" || nodes[0].Tag == "" {
		t.Fatalf("expected one native Mihomo node, got %v", nodes)
	}
	return nodes[0].Tag
}

func nodeEgressEcho(t *testing.T) int {
	t.Helper()
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp4", tcp.Addr().String())
	if err != nil {
		_ = tcp.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcp.Close(); _ = udp.Close() })
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				var ping [1]byte
				if _, err := io.ReadFull(conn, ping[:]); err == nil {
					ip, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
					_, _ = io.WriteString(conn, ip)
				}
			}()
		}
	}()
	go func() {
		var ping [16]byte
		for {
			_, peer, err := udp.ReadFrom(ping[:])
			if err != nil {
				return
			}
			ip, _, _ := net.SplitHostPort(peer.String())
			_, _ = udp.WriteTo([]byte(ip), peer)
		}
	}()
	return tcp.Addr().(*net.TCPAddr).Port
}

func nodeEgressExchange(port, dest int, user, network string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := tuic.SocksRelay{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Password: user + "-pass"}
	target := &tuic.Address{Type: tuic.AddrTypeIPv4, IP: net.IPv4(127, 0, 0, 1), Port: uint16(dest)}
	if network == "tcp" {
		c, err := r.DialTCP(ctx, user, target)
		if err != nil {
			return "", err
		}
		defer c.Close()
		due, _ := ctx.Deadline()
		_ = c.SetDeadline(due)
		if _, err := c.Write([]byte{'P'}); err != nil {
			return "", err
		}
		var buf [64]byte
		n, err := c.Read(buf[:])
		return string(buf[:n]), err
	}
	s, err := r.DialUDP(ctx, user)
	if err != nil {
		return "", err
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { _ = s.Close() })
	defer stop()
	if _, err := s.Send(target, []byte{'P'}); err != nil {
		return "", err
	}
	var buf [128]byte
	_, msg, err := s.Receive(buf[:])
	return string(msg), err
}
