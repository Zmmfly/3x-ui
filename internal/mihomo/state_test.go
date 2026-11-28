package mihomo

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Cause the real Tailscale adapter to create a machine key using a loopback
// control URL. Completing a registration is unnecessary to exercise the state store.
func TestOverlayIdentityIsPrivateAndSurvivesAPanelRestart(t *testing.T) {
	bin, err := binaryPath()
	if err != nil {
		t.Fatal(err)
	}
	requireBinary(t, bin)
	db := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", db)
	var manager Manager
	t.Cleanup(manager.Stop)
	outbound := func(name string) map[string]any {
		return native(name, map[string]any{
			"name": name, "type": "tailscale", "control-url": "http://127.0.0.1:9", "hostname": "private-fixture",
		})
	}
	a, b := outbound("overlay-a"), outbound("overlay-b")
	if err := Validate([]json.RawMessage{mustJSON(t, a), mustJSON(t, b)}); err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(db, "mihomo")
	if _, err := os.Stat(stateRoot); !os.IsNotExist(err) {
		t.Fatal("candidate validation created persistent state")
	}
	var original string
	for generation := range 2 {
		_, plan, err := manager.Compile(mustJSON(t, []any{a, b}))
		if err != nil {
			t.Fatal(err)
		}
		port, err := availablePort()
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(plan.document, &doc); err != nil {
			t.Fatal(err)
		}
		doc["listeners"] = append(doc["listeners"].([]any), map[string]any{
			"name": "local-test", "type": "tunnel", "target": "10.144.0.1:9",
			"listen": "127.0.0.1", "port": port, "network": []string{"tcp"}, "proxy": managedName("overlay-a"),
		})
		plan.document = mustJSON(t, doc)
		finish, err := manager.Stage(plan)
		if err != nil {
			t.Fatal(err)
		}
		if err := finish(true); err != nil {
			t.Fatal(err)
		}
		idA := plan.stateNodes[managedName("overlay-a")]
		idB := plan.stateNodes[managedName("overlay-b")]
		if idA == "" || idA == idB {
			t.Fatal("overlay state directories are not scoped to individual nodes")
		}
		file := filepath.Join(stateRoot, idA, "tailscaled.state")
		attempt, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = attempt.Write([]byte("hello"))
		deadline := time.Now().Add(10 * time.Second)
		var machineKey string
		for time.Now().Before(deadline) {
			var state map[string]string
			data, err := os.ReadFile(file)
			if err == nil && json.Unmarshal(data, &state) == nil && state["_machinekey"] != "" {
				machineKey = state["_machinekey"]
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = attempt.Close()
		if machineKey == "" {
			t.Fatal("Tailscale did not create a machine identity")
		}
		if generation == 0 {
			original = machineKey
			_, replacement, err := manager.Compile(mustJSON(t, []any{a}))
			if err != nil {
				t.Fatal(err)
			}
			before := manager.active
			finish, err := manager.Stage(replacement)
			if err != nil {
				t.Fatal(err)
			}
			if before.alive() {
				_ = finish(false)
				t.Fatal("two generations could own the same overlay identity")
			}
			if err := finish(false); err != nil || manager.active.plan != plan || !manager.active.alive() {
				t.Fatalf("failed candidate did not restore the previous bridge: %v", err)
			}
		} else if machineKey != original {
			t.Fatal("restarting the panel changed the overlay identity")
		}
		if _, err := os.Stat(filepath.Join(stateRoot, idB, "tailscaled.state")); !os.IsNotExist(err) {
			t.Fatal("unused overlay node adopted an active node's identity")
		}
		manager.Stop()
	}
}
