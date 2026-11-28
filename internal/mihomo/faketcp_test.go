package mihomo

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

// Hysteria's FakeTCP dialer cannot honor a parent. Keep the original adapter
// for validation and fail that one runtime node closed. Other users of the
// same bridge remain independent.
func TestFakeTCPImportedAndUnavailableParentIsScopedToNode(t *testing.T) {
	fake := native("hy", map[string]any{
		"name": "fake", "type": "hysteria", "server": "127.0.0.1", "port": 17443,
		"obfs-protocol": "faketcp", "up": 100, "down": 100, "auth-str": "fixture",
	})
	ordinary := native("regular", map[string]any{"name": "normal", "type": "direct"})
	bin, err := binaryPath()
	if err != nil {
		t.Fatal(err)
	}
	requireBinary(t, bin)
	if err := Validate([]json.RawMessage{mustJSON(t, fake), mustJSON(t, ordinary)}); err != nil {
		t.Fatal(err)
	}
	parent := map[string]any{
		"name": "xui-parent-" + strings.Repeat("e", 64), "type": "ss", "server": "127.0.0.1", "port": 15444,
		"cipher": method, "udp": true, "password": freshKey() + ":" + freshKey(),
	}
	fake["settings"].(map[string]any)["upstreamProxy"] = parent
	var manager Manager
	t.Cleanup(manager.Stop)
	_, plan, err := manager.Compile(mustJSON(t, []any{fake, ordinary}))
	if err != nil {
		t.Fatal(err)
	}
	finish, err := manager.Stage(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(true); err != nil {
		t.Fatal(err)
	}
	if handler, err := manager.ActiveOutbound(fake); err == nil || handler["protocol"] != "blackhole" {
		t.Fatal("unusable Hysteria transport was allowed to silently bypass its upstream")
	}
	if _, err := manager.ActiveOutbound(ordinary); err != nil {
		t.Fatalf("unrelated adapter stopped working: %v", err)
	}
}

func TestFakeTCPCapabilityAndCommandScope(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux implements the raw transport")
	}
	proxy := map[string]any{"type": "hysteria", "obfs-protocol": "udp", "protocol": "faketcp"}
	if usesFakeTCP(proxy) {
		t.Fatal("obfs-protocol must take precedence")
	}
	proxy["obfs-protocol"] = "faketcp"
	if !usesFakeTCP(proxy) || fakeTCPUnavailable(proxy, func() bool { return true }) != "" {
		t.Fatal("native Linux transport unavailable despite a usable raw socket")
	}
	if reason := fakeTCPUnavailable(proxy, func() bool { return false }); !strings.Contains(reason, "CAP_NET_RAW") {
		t.Fatal("missing CAP_NET_RAW was not explained")
	}
	home := t.TempDir()
	cmd, err := command(t.Context(), home, "", true)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, v := range cmd.Env {
		if after, ok := strings.CutPrefix(v, "PATH="); ok {
			dirs = append(dirs, after)
		}
	}
	if len(dirs) != 1 {
		t.Fatalf("expected one private executable search directory, got %v", dirs)
	}
	kids, err := os.ReadDir(dirs[0])
	if err != nil || len(kids) != 1 || kids[0].Name() != "sh" {
		t.Fatalf("the raw transport can run programs outside the readiness shell: %v", err)
	}
}
