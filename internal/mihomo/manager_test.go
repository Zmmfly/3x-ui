package mihomo

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func managedName(name string) string {
	digest := sha256.Sum256([]byte(name))
	return fmt.Sprintf("xui-clash-%x", digest[:12])
}

func native(tag string, proxy map[string]any) map[string]any {
	proxy["name"] = managedName(proxy["name"].(string))
	return map[string]any{"protocol": "mihomo", "tag": tag, "settings": map[string]any{"proxy": proxy}}
}

func TestCompileUsesOneAuthenticatedEndpointAndPreservesOrder(t *testing.T) {
	var manager Manager
	ordinary := []byte(`[ { "protocol" : "freedom", "tag" : "first" } ]`)
	cfg, plan, err := manager.Compile(ordinary)
	if err != nil || plan != nil || !bytes.Equal(cfg, ordinary) {
		t.Fatalf("ordinary config changed: %s %v %v", cfg, plan, err)
	}
	input := mustJSON(t, []any{
		native("tag α", map[string]any{"name": "node-a", "type": "direct"}),
		json.RawMessage(`{"protocol":"freedom","tag":"direct"}`),
		native("tag β", map[string]any{"name": "node-b", "type": "reject"}),
	})
	cfg, plan, err = manager.Compile(input)
	if err != nil {
		t.Fatal(err)
	}
	again, same, err := manager.Compile(input)
	if err != nil || same != plan || !bytes.Equal(cfg, again) {
		t.Fatal("unchanged preview changed bridge identity")
	}
	var obs []struct {
		Protocol string
		Tag      string
		Settings struct {
			Address, Password string
			Port              int
		}
	}
	if err := json.Unmarshal(cfg, &obs); err != nil {
		t.Fatal(err)
	}
	if len(obs) != 3 || obs[0].Tag != "tag α" || obs[2].Tag != "tag β" || obs[1].Protocol != "freedom" ||
		obs[0].Protocol != "shadowsocks" || obs[2].Protocol != "shadowsocks" ||
		obs[0].Settings.Port != plan.port || obs[2].Settings.Port != plan.port ||
		obs[0].Settings.Address != "127.0.0.1" || obs[0].Settings.Password == obs[2].Settings.Password {
		t.Fatal("wrong bridge handler order, address, or per-node credentials")
	}
}

func requireBinary(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		t.Skipf("integration binary unavailable: %s", path)
	}
	return path
}

func TestNativeCheckAndFailedApplyPreserveLiveGeneration(t *testing.T) {
	path, err := binaryPath()
	if err != nil {
		t.Fatal(err)
	}
	requireBinary(t, path)
	var manager Manager
	t.Cleanup(manager.Stop)
	good := native("a", map[string]any{"name": "node-a", "type": "direct"})
	bad := native("a", map[string]any{"name": "node-a", "type": "unsupported-fixture"})
	if err := Validate([]json.RawMessage{mustJSON(t, bad)}); err == nil {
		t.Fatal("invalid native proxy passed native-core validation")
	}
	if err := Validate([]json.RawMessage{mustJSON(t, good)}); err != nil {
		t.Fatal(err)
	}
	_, active, err := manager.Compile(mustJSON(t, []any{good}))
	if err != nil {
		t.Fatal(err)
	}
	commit, err := manager.Stage(active)
	if err != nil {
		t.Fatal(err)
	}
	commit(true)
	if projected, err := manager.ActiveOutbound(good); err != nil || projected["tag"] != "a" || projected["protocol"] != "shadowsocks" {
		t.Fatal("active native node was not available for a manual probe")
	}
	_, invalid, err := manager.Compile(mustJSON(t, []any{bad}))
	if err != nil {
		t.Fatal(err)
	}
	if cancel, err := manager.Stage(invalid); err == nil {
		cancel(false)
		t.Fatal("invalid update displaced a working bridge")
	}
	if manager.active.plan != active || !manager.active.alive() {
		t.Fatal("lost previous generation on native-core refusal")
	}
	different := native("b", map[string]any{"name": "node-b", "type": "direct"})
	_, candidate, err := manager.Compile(mustJSON(t, []any{different}))
	if err != nil {
		t.Fatal(err)
	}
	commit, err = manager.Stage(candidate)
	if err != nil {
		t.Fatal(err)
	}
	commit(false) // Xray rejected the downstream candidate
	if manager.active.plan != active || !manager.active.alive() {
		t.Fatal("lost previous generation on Xray refusal")
	}
	prior := manager.active
	_ = prior.cmd.Process.Kill()
	<-prior.done
	if !manager.Crashed() {
		t.Fatal("watchdog missed a dead bridge")
	}
	_, recovered, err := manager.Compile(mustJSON(t, []any{good}))
	if err != nil {
		t.Fatal(err)
	}
	commit, err = manager.Stage(recovered)
	if err != nil {
		t.Fatal(err)
	}
	commit(true)
	if manager.Crashed() || manager.active == prior || !manager.active.alive() {
		t.Fatal("failed to recover the crashed bridge")
	}
	last := manager.active
	commit, err = manager.Stage(nil)
	if err != nil {
		t.Fatal(err)
	}
	commit(true)
	if last.alive() || manager.active != nil {
		t.Fatal("last subscription removal left a process running")
	}
}

func TestXrayMihomoBridgeRoutesTCPAndUDPViaNativeSnell(t *testing.T) {
	path, err := binaryPath()
	if err != nil {
		t.Fatal(err)
	}
	requireBinary(t, path)
	xray := requireBinary(t, os.Getenv("XRAY_E2E_BINARY"))

	target, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Close() })
	udp, err := net.ListenPacket("udp4", target.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	go func() {
		var payload [1200]byte
		for {
			n, a, err := udp.ReadFrom(payload[:])
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(payload[:n], a)
		}
	}()

	snellPort, err := availablePort()
	if err != nil {
		t.Fatal(err)
	}
	snellKey := freshKey()
	snellCfg := mustJSON(t, map[string]any{
		"mode": "rule", "find-process-mode": "off",
		"listeners": []any{map[string]any{"name": "fixture", "listen": "127.0.0.1", "port": snellPort, "type": "snell", "version": 4, "psk": snellKey, "udp": true, "proxy": "DIRECT"}},
		"rules":     []string{"MATCH,REJECT"},
	})
	snell, err := start(&Plan{port: snellPort, document: snellCfg, readyText: fmt.Sprintf("Snell[fixture] inbound listening at: 127.0.0.1:%d", snellPort)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snell.stop)
	var manager Manager
	t.Cleanup(manager.Stop)
	out, plan, err := manager.Compile(mustJSON(t, []any{
		native("a", map[string]any{"name": "snell-a", "type": "snell", "version": 4, "server": "127.0.0.1", "port": snellPort, "psk": snellKey, "udp": true}),
		native("b", map[string]any{"name": "reject-b", "type": "reject"}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	commit, err := manager.Stage(plan)
	if err != nil {
		t.Fatal(err)
	}
	commit(true)
	var inbounds, rules []any
	ports := map[string]int{}
	for _, tag := range []string{"a", "b"} {
		port, err := availablePort()
		if err != nil {
			t.Fatal(err)
		}
		ports[tag] = port
		inbounds = append(inbounds, map[string]any{"tag": tag, "protocol": "dokodemo-door", "listen": "127.0.0.1", "port": port, "settings": map[string]any{"network": "tcp,udp", "address": "127.0.0.1", "port": target.Addr().(*net.TCPAddr).Port}})
		rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{tag}, "outboundTag": tag})
	}
	doc := mustJSON(t, map[string]any{"outbounds": json.RawMessage(out), "inbounds": inbounds, "routing": map[string]any{"rules": rules}})
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	core := exec.Command(xray, "run", "-c", cfg)
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Process.Kill(); _ = core.Wait() })
	addr := func(tag string) string { return fmt.Sprintf("127.0.0.1:%d", ports[tag]) }
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr("a"), 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for Xray: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, tag := range []string{"a", "b"} {
		for _, network := range []string{"tcp", "udp"} {
			c, err := net.DialTimeout(network, addr(tag), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_, err = c.Write([]byte("marker"))
			var reply [6]byte
			if err == nil {
				_, err = io.ReadFull(c, reply[:])
			}
			c.Close()
			success := err == nil && string(reply[:]) == "marker"
			if success != (tag == "a") {
				t.Fatalf("node %s %s round trip: %q %v", tag, network, reply, err)
			}
		}
	}
}
