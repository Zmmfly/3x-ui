package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	statscmd "github.com/xtls/xray-core/app/stats/command"
	"golang.org/x/net/proxy"

	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/tuic"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func healthyPoolMember() model.OutboundHealth {
	return model.OutboundHealth{Healthy: true, DelayMs: 10, Stability: 1, CheckedAt: time.Now().UnixMilli()}
}

func TestEgressPoolWeightsUseMeasuredHealthLatencyStabilityAndLoad(t *testing.T) {
	pool := model.OutboundPool{Id: 7, Members: []string{"a", "b", "b", "missing"}}
	for _, tc := range []struct {
		name   string
		change func(*model.OutboundHealth)
	}{
		{"delay", func(h *model.OutboundHealth) { h.DelayMs = 150 }},
		{"jitter", func(h *model.OutboundHealth) { h.JitterMs = 80 }},
		{"stability", func(h *model.OutboundHealth) { h.Stability = 0.15 }},
		{"load", func(h *model.OutboundHealth) { h.LoadBps = 10 << 20 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := healthyPoolMember()
			tc.change(&b)
			health := map[string]model.OutboundHealth{"a": healthyPoolMember(), "b": b}
			weights := PoolMemberWeights(pool, health)
			if weights["b"] <= 0 || weights["a"] <= weights["b"] || weights["missing"] != 0 {
				t.Fatalf("weights = %v", weights)
			}
			weightsAgain := PoolMemberWeights(model.OutboundPool{Members: []string{"b", "a"}}, health)
			if !reflect.DeepEqual(weights, weightsAgain) {
				t.Fatalf("membership order or duplicates changed the weights")
			}
			b.Healthy = false
			health["b"] = b
			if w := PoolMemberWeights(pool, health); w["b"] != 0 || w["a"] == 0 {
				t.Fatalf("unhealthy weights = %v", w)
			}
		})
	}
}

func TestEgressPoolProjectionPreservesUnmanagedConfig(t *testing.T) {
	cfg := &xray.Config{
		OutboundConfigs: []byte(`[{"tag":"ordinary","protocol":"freedom","custom":9007199254740993}]`),
		RouterConfig:    []byte(`{"rules":[{"inboundTag":["old"],"outboundTag":"ordinary"}],"balancers":[{"tag":"user-balancer","selector":["ordinary"]}]}`),
		Policy:          []byte(`{"levels":{"0":{"connIdle":666}},"system":{"statsInboundUplink":true}}`),
	}
	ob, router, policy := slices.Clone(cfg.OutboundConfigs), slices.Clone(cfg.RouterConfig), slices.Clone(cfg.Policy)
	if err := injectEgressPools(cfg, nil, nil, poolHandoff{}); err != nil || !bytes.Equal(ob, cfg.OutboundConfigs) || !bytes.Equal(router, cfg.RouterConfig) || !bytes.Equal(policy, cfg.Policy) {
		t.Fatal("a configuration without pools changed", err)
	}
	p := model.OutboundPool{Id: 7, Members: []string{"ordinary"}}
	health := map[string]model.OutboundHealth{"ordinary": healthyPoolMember()}
	if err := injectEgressPools(cfg, []model.OutboundPool{p}, health, poolHandoff{10555, []byte("test")}); err != nil {
		t.Fatal(err)
	}
	var out []json.RawMessage
	if err := json.Unmarshal(cfg.OutboundConfigs, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out[0], []byte("9007199254740993")) || !bytes.Contains(out[0], []byte("ordinary")) {
		t.Fatal("changed unmanaged first outbound or lost precision")
	}
	if !bytes.Contains(cfg.RouterConfig, []byte("user-balancer")) || !bytes.Contains(cfg.Policy, []byte("666")) {
		t.Fatal("discarded an existing setting")
	}
	// Adding a colliding managed prefix cannot mutate an existing configuration.
	old := slices.Clone(cfg.OutboundConfigs)
	if err := injectEgressPools(cfg, []model.OutboundPool{p}, health, poolHandoff{10555, []byte("test")}); err == nil || !bytes.Equal(old, cfg.OutboundConfigs) {
		t.Fatal("did not reject tag collision atomically")
	}
}

func TestEgressPoolDoesNotEnterAnUnrelatedWildcardBalancer(t *testing.T) {
	cfg := &xray.Config{
		OutboundConfigs: []byte(`[{"tag":"vpn","protocol":"socks"},{"tag":"_backup","protocol":"socks"}]`),
		RouterConfig:    []byte(`{"balancers":[{"tag":"all","selector":[""]},{"tag":"under","selector":"_"}]}`),
		Observatory:     []byte(`{"subjectSelector":[""]}`),
	}
	if err := injectEgressPools(cfg, []model.OutboundPool{{Id: 1, Members: []string{"vpn"}}}, nil, poolHandoff{10122, []byte("test")}); err != nil {
		t.Fatal(err)
	}
	var router struct {
		Balancers []struct {
			Tag      string
			Selector []string
		}
	}
	var observer struct{ SubjectSelector []string }
	if err := json.Unmarshal(cfg.RouterConfig, &router); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cfg.Observatory, &observer); err != nil {
		t.Fatal(err)
	}
	old := []string{"_backup", "vpn"}
	if !slices.Equal(router.Balancers[0].Selector, old) || !slices.Equal(router.Balancers[1].Selector, []string{"_backup"}) || !slices.Equal(observer.SubjectSelector, old) {
		t.Fatalf("existing outbound selectors changed scope: %+v %+v", router, observer)
	}
}

func TestEgressPoolStoredMemberIsRoutedByEffectiveConfig(t *testing.T) {
	previousReconcile := isNeedXrayReconcile.Load()
	t.Cleanup(func() { isNeedXrayReconcile.Store(previousReconcile) })
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	template := `{"outbounds":[{"tag":"normal","protocol":"freedom"},{"tag":"member","protocol":"socks","settings":{"address":"127.0.0.1","port":10111}}]}`
	if err := (&XraySettingService{}).SaveXraySetting(template); err != nil {
		t.Fatal(err)
	}
	s := &EgressPoolService{}
	p, err := s.Save(0, "Pool", []string{"member"})
	if err != nil {
		t.Fatal(err)
	}
	observed := healthyPoolMember()
	observed.Tag = "member"
	if err := s.ApplyHealth([]model.OutboundHealth{observed}); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !outboundTagExists(cfg.OutboundConfigs, p.Tag) || !bytes.Contains(cfg.RouterConfig, []byte(poolMemberRulePrefix(p.Id))) || !bytes.Contains(cfg.RouterConfig, []byte(`"outboundTag":"member"`)) {
		t.Fatalf("stored pool was not routed in generated config")
	}
	if err := s.Delete(p.Id); err != nil {
		t.Fatal(err)
	}
	cfg, err = (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !outboundTagExists(cfg.OutboundConfigs, p.Tag) || bytes.Contains(cfg.RouterConfig, []byte(poolMemberRulePrefix(p.Id))) {
		t.Fatal("retired pool should keep a closed handler")
	}
}

func TestRetiredPoolRetainsBlackholeAndPreservesRoutingScript(t *testing.T) {
	cfg := &xray.Config{RouterConfig: []byte(`{"script":"custom.lua"}`), OutboundConfigs: []byte(`[{"tag":"first","protocol":"freedom"}]`)}
	pool := model.OutboundPool{Id: 3, Members: []string{"old"}}
	pool.DeletedAt.Valid = true
	if err := injectEgressPools(cfg, []model.OutboundPool{pool}, nil, poolHandoff{}); err != nil {
		t.Fatal(err)
	}
	var out []struct{ Tag, Protocol string }
	if err := json.Unmarshal(cfg.OutboundConfigs, &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].Tag != "first" || out[1].Tag != "xui-pool-3" || out[1].Protocol != "blackhole" {
		t.Fatalf("outbounds %s", cfg.OutboundConfigs)
	}
	if string(cfg.RouterConfig) != `{"script":"custom.lua"}` || len(cfg.Policy) > 0 || len(cfg.InboundConfigs) > 0 {
		t.Fatal("retired pool changed active routing")
	}
}

func TestRetiredPoolKeepsWildcardAndPrivateLookingUserTag(t *testing.T) {
	cfg := &xray.Config{OutboundConfigs: []byte(`[{"tag":"_xui-egress-pool-user","protocol":"freedom"}]`), RouterConfig: []byte(`{"balancers":[{"tag":"all","selector":[""]}]}`)}
	if err := injectEgressPools(cfg, []model.OutboundPool{{Id: 1}}, nil, poolHandoff{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cfg.RouterConfig, []byte(`"selector":["_xui-egress-pool-user"]`)) {
		t.Fatalf("old wildcard includes retired pool: %s", cfg.RouterConfig)
	}
}

type poolPeer struct {
	addr string
	stop func()
}

func TestEgressPoolHealthDoesNotReplaceHandoffListener(t *testing.T) {
	members := []string{"a", "b", "c", "d", "e"}
	pool := model.OutboundPool{Id: 3, Members: members}
	var outbounds []map[string]string
	for _, member := range members {
		outbounds = append(outbounds, map[string]string{"tag": member, "protocol": "freedom"})
	}
	bridge := poolHandoff{14040, []byte("stable")}
	build := func(healthy int) *xray.Config {
		health := make(map[string]model.OutboundHealth)
		for _, member := range members[:healthy] {
			health[member] = healthyPoolMember()
		}
		cfg := &xray.Config{OutboundConfigs: mustJSON(t, outbounds)}
		if err := injectEgressPools(cfg, []model.OutboundPool{pool}, health, bridge); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	full := build(len(members))
	for _, healthy := range []int{1, 0} {
		partial := build(healthy)
		if !reflect.DeepEqual(full.InboundConfigs, partial.InboundConfigs) {
			t.Fatal("a health-only change replaced the authenticated pool listener")
		}
		if bytes.Equal(full.RouterConfig, partial.RouterConfig) {
			t.Fatal("the router did not pick up the new pool membership")
		}
	}
}

func startPoolPeer(t *testing.T, marker byte) poolPeer {
	t.Helper()
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp4", tcp.Addr().String())
	if err != nil {
		tcp.Close()
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() { once.Do(func() { _ = tcp.Close(); _ = udp.Close() }) }
	t.Cleanup(stop)
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				var req [1]byte
				if _, err := io.ReadFull(c, req[:]); err == nil {
					_, _ = c.Write([]byte{marker})
				}
			}(conn)
		}
	}()
	go func() {
		var packet [64]byte
		for {
			_, addr, err := udp.ReadFrom(packet[:])
			if err != nil {
				return
			}
			_, _ = udp.WriteTo([]byte{marker}, addr)
		}
	}()
	return poolPeer{tcp.Addr().String(), stop}
}

func poolRequest(network, addr string, timeout time.Duration) (byte, error) {
	c, err := net.DialTimeout(network, addr, timeout)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err = c.Write([]byte{'?'}); err != nil {
		return 0, err
	}
	var b [1]byte
	_, err = io.ReadFull(c, b[:])
	return b[0], err
}

// Send through the real dispatcher and assert which local peer answered each
// TCP connection and UDP flow as member weights and availability change.
func TestEgressPoolWeightedTCPAndUDPRealCore(t *testing.T) {
	bin := os.Getenv("XRAY_E2E_BINARY")
	if bin == "" {
		t.Skip("set XRAY_E2E_BINARY to the xray binary built from go.mod")
	}
	base, a, b := startPoolPeer(t, 'F'), startPoolPeer(t, 'A'), startPoolPeer(t, 'B')
	var ports [5]int
	var reservations []net.Listener
	for i := range ports {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, l)
		ports[i] = l.Addr().(*net.TCPAddr).Port
	}
	for _, l := range reservations {
		l.Close()
	}
	poolPort, plainPort, apiPort, meterPort, handoffPort := ports[0], ports[1], ports[2], ports[3], ports[4]
	pool := model.OutboundPool{Id: 17, Members: []string{"a", "b"}}
	h := map[string]model.OutboundHealth{"a": healthyPoolMember(), "b": healthyPoolMember()}
	slow := h["b"]
	slow.LoadBps = 5 << 20
	h["b"] = slow
	baseHost, basePort, err := net.SplitHostPort(base.addr)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	accessLog := filepath.Join(dir, "access.log")
	outbound := func(tag string, peer poolPeer) any {
		return map[string]any{"tag": tag, "protocol": "freedom", "settings": map[string]any{"redirect": peer.addr}}
	}
	makeConfig := func() *xray.Config {
		tun := func(tag string, port int) xray.InboundConfig {
			return xray.InboundConfig{
				Tag: tag, Port: port, Listen: mustJSON(t, "127.0.0.1"), Protocol: "tunnel",
				Settings: []byte(`{"network":"tcp,udp","rewriteAddress":"` + baseHost + `","rewritePort":` + basePort + `}`),
			}
		}
		cfg := &xray.Config{
			LogConfig:       mustJSON(t, map[string]string{"loglevel": "warning", "access": accessLog}),
			API:             mustJSON(t, map[string]any{"tag": "api", "services": []string{"HandlerService", "RoutingService", "StatsService"}}),
			OutboundConfigs: mustJSON(t, []any{outbound("default", base), outbound("a", a), outbound("b", b)}),
			RouterConfig: mustJSON(t, map[string]any{"rules": []any{
				map[string]any{"inboundTag": []string{"api"}, "outboundTag": "api"},
				map[string]any{"inboundTag": []string{"pool-in"}, "outboundTag": "xui-pool-17"},
				map[string]any{"inboundTag": []string{"meter"}, "user": []string{"alice"}, "outboundTag": "xui-pool-17"},
			}}),
			InboundConfigs: []xray.InboundConfig{tun("pool-in", poolPort), tun("plain", plainPort), tun("api", apiPort)},
		}
		cfg.InboundConfigs = append(cfg.InboundConfigs, xray.InboundConfig{Tag: "meter", Listen: mustJSON(t, "127.0.0.1"), Protocol: "socks", Port: meterPort, Settings: []byte(`{"auth":"password","udp":true,"ip":"127.0.0.1","accounts":[{"user":"alice","pass":"one"},{"user":"bob","pass":"two"}]}`)})
		cfg.Policy = []byte(`{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true}}}`)
		if err := injectEgressPools(cfg, []model.OutboundPool{pool}, h, poolHandoff{handoffPort, []byte("test")}); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if err := os.Symlink(bin, filepath.Join(dir, xray.GetBinaryName())); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XUI_BIN_FOLDER", dir)
	proc := xray.NewTestProcess(makeConfig(), filepath.Join(dir, "test.json"))
	if err := proc.Start(); err != nil {
		t.Fatalf("start core: %v", err)
	}
	t.Cleanup(func() { _ = proc.Stop() })
	plainAddr, poolAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(plainPort)), net.JoinHostPort("127.0.0.1", strconv.Itoa(poolPort))
	deadline := time.Now().Add(12 * time.Second)
	for {
		reply, err := poolRequest("tcp4", plainAddr, 300*time.Millisecond)
		if err == nil && reply == 'F' {
			break
		}
		if time.Now().After(deadline) || !proc.IsRunning() {
			t.Fatalf("core not ready: %v, %s", err, strings.TrimSpace(proc.GetResult()))
		}
		time.Sleep(30 * time.Millisecond)
	}
	verify := func(want map[string]int) {
		t.Helper()
		n := want["a"] + want["b"]
		for _, network := range []string{"tcp4", "udp4"} {
			got := map[byte]int{}
			for range n {
				m, err := poolRequest(network, poolAddr, 3*time.Second)
				if err != nil {
					t.Fatalf("%s request: %v (%s)", network, err, proc.GetResult())
				}
				got[m]++
			}
			if got['A'] != want["a"] || got['B'] != want["b"] || got['F'] != 0 {
				t.Fatalf("%s upstream counts = %v, wanted %v", network, got, want)
			}
		}
	}
	// Each account sends one byte over TCP and one over native SOCKS UDP.
	api := &xray.XrayAPI{}
	if err := api.Init(apiPort); err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	meterAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(meterPort))
	baseDest, err := net.ResolveUDPAddr("udp4", base.addr)
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []proxy.Auth{{User: "alice", Password: "one"}, {User: "bob", Password: "two"}} {
		d, err := proxy.SOCKS5("tcp", meterAddr, &user, proxy.Direct)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := d.Dial("tcp", base.addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		if _, err = conn.Write([]byte{'?'}); err != nil {
			t.Fatal(err)
		}
		var response [1]byte
		if _, err = io.ReadFull(conn, response[:]); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		relay := &tuic.SocksRelay{Addr: meterAddr, Password: user.Password}
		assoc, err := relay.DialUDP(t.Context(), user.User)
		if err != nil {
			t.Fatal(err)
		}
		timer := time.AfterFunc(2*time.Second, func() { _ = assoc.Close() })
		_, sendErr := assoc.Send(&tuic.Address{Type: tuic.AddrTypeIPv4, IP: baseDest.IP, Port: uint16(baseDest.Port)}, []byte{'?'})
		_, packet, readErr := assoc.Receive(make([]byte, 64))
		timer.Stop()
		_ = assoc.Close()
		if sendErr != nil || readErr != nil || len(packet) != 1 {
			t.Fatalf("native UDP reply: %q, send=%v read=%v", packet, sendErr, readErr)
		}
		for _, m := range []byte{response[0], packet[0]} {
			if (user.User == "alice" && m != 'A' && m != 'B') || (user.User == "bob" && m != 'F') {
				t.Fatalf("%s used wrong upstream %q", user.User, m)
			}
		}
		for _, flow := range []string{"uplink", "downlink"} {
			got, err := (*api.StatsServiceClient).GetStats(context.Background(), &statscmd.GetStatsRequest{Name: "user>>>" + user.User + ">>>traffic>>>" + flow})
			if err != nil {
				t.Fatal(err)
			}
			if got.GetStat().GetValue() != 2 {
				t.Fatalf("%s user %s counted %d bytes for two bytes", user.User, flow, got.GetStat().GetValue())
			}
		}
	}
	poolAccount := poolInternalPrefix + "17-client"
	ticketAccount := poolInternalPrefix + "17-t00000000-0"
	bridge := poolHandoff{handoffPort, []byte("test")}
	for _, badAuth := range []*proxy.Auth{nil, {User: ticketAccount, Password: bridge.password(poolAccount)}} {
		d, err := proxy.SOCKS5("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(handoffPort)), badAuth, proxy.Direct)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := d.Dial("tcp", base.addr); err == nil {
			c.Close()
			t.Fatal("internal handoff accepted missing or mismatched ticket credentials")
		}
	}
	want := PoolMemberWeights(pool, h)
	if want["a"] <= want["b"] {
		t.Fatalf("ignored live load: %v", want)
	}
	verify(want)
	deadline = time.Now().Add(3 * time.Second)
	for {
		raw, err := os.ReadFile(accessLog)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(bridge.password(poolAccount))) || bytes.Contains(raw, []byte(bridge.password(ticketAccount))) {
			t.Fatal("pool or ticket credentials appeared in the operator access log")
		}
		lines := string(raw)
		if strings.Contains(lines, "[meter -> xui-pool-17]") &&
			strings.Contains(lines, "["+poolBridgeTag+" -> "+ticketAccount+"]") &&
			strings.Contains(lines, "["+poolBridgeTag+" -> a]") &&
			strings.Contains(lines, "["+poolBridgeTag+" -> b]") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the access log lost one of the account, ticket or final member routes")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h["a"], h["b"] = h["b"], h["a"]
	flipped := PoolMemberWeights(pool, h)
	if flipped["a"] >= flipped["b"] {
		t.Fatalf("weighted distribution did not invert: %v", flipped)
	}
	saveDuringTest(t, proc, makeConfig())
	verify(flipped)
	a.stop()
	down := h["a"]
	down.Healthy = false
	h["a"] = down
	saveDuringTest(t, proc, makeConfig())
	verify(PoolMemberWeights(pool, h))
	b.stop()
	down = h["b"]
	down.Healthy = false
	h["b"] = down
	saveDuringTest(t, proc, makeConfig())
	for _, network := range []string{"tcp4", "udp4"} {
		if m, err := poolRequest(network, poolAddr, 350*time.Millisecond); err == nil {
			t.Fatalf("empty pool leaked %s to upstream %q", network, m)
		}
		if m, err := poolRequest(network, plainAddr, 2*time.Second); err != nil || m != 'F' {
			t.Fatalf("unmanaged %s default route changed: %q %v", network, m, err)
		}
	}
}
