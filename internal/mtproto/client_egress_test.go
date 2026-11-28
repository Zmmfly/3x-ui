package mtproto

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestClientEgressAuthenticatesMatchedSecrets(t *testing.T) {
	inst := Instance{Id: 9, Port: 443, XrayRoutePort: 18101, RouteThroughXray: true, ClientEgress: true}
	cfg := renderConfig(inst, 12000, "api-token")
	prefix := "proxies = [\""
	_, raw, found := strings.Cut(cfg, prefix)
	if !found {
		t.Fatal("missing mtg egress proxy")
	}
	raw, _, _ = strings.Cut(raw, "\"")
	upstream, err := url.Parse(raw)
	if err != nil || upstream.Scheme != "socks5+secret" || upstream.Host != "127.0.0.1:18101" {
		t.Fatalf("incorrect client-aware bridge scheme or address")
	}
	if upstream.User.Username() != relayControlUser || upstream.User.Username() == RelayUsername(relayControlUser) {
		t.Fatal("mtg control identity overlaps a client identity")
	}
	password, ok := upstream.User.Password()
	if !ok || password == "" || password == "api-token" || password != RelayPassword(9) || password == RelayPassword(10) {
		t.Fatal("bridge missing an independent per-inbound credential")
	}
	if RelayUsername("account") != "account" {
		t.Fatal("ordinary MTProto identifier changed")
	}
	long := strings.Repeat("用", 100)
	if user := RelayUsername(long); len(user) > 255 || user == RelayUsername(long+"a") || user == RelayUsername(user) {
		t.Fatal("long MTProto names do not fit distinctly in SOCKS5 authentication")
	}
	legacy := inst
	legacy.ClientEgress = false
	if inst.structuralFingerprint() == legacy.structuralFingerprint() || !strings.Contains(renderConfig(legacy, 12000, ""), "socks5://127.0.0.1:18101") {
		t.Fatal("switching between old and client-aware routing would leave the old mtg running")
	}
}

func TestClientEgressPreservesNativeSecretRouteOnReload(t *testing.T) {
	inst := Instance{
		Id: 9, Port: 443, XrayRoutePort: 18101, RouteThroughXray: true, ClientEgress: true, NativeControl: true,
		Secrets: []SecretEntry{{Name: "pinned", Secret: "one"}, {Name: "direct", Secret: "two"}},
	}
	before := inst.secretsFingerprint()
	structure := inst.structuralFingerprint()
	inst.DirectSecrets = []string{"direct"}
	config := renderConfig(inst, 12345, "")
	if before == inst.secretsFingerprint() || structure != inst.structuralFingerprint() {
		t.Fatal("a new per-secret route must hot-reload without restarting other clients")
	}
	if !strings.Contains(config, "[native-egress]\n\"direct\" = true\n") || strings.Contains(config, "\"pinned\" = true") {
		t.Fatal("native sidecar route did not preserve per-secret selection")
	}
	if !strings.Contains(config, "native-control=true") {
		t.Fatal("sidecar metadata must retain the original direct path")
	}
}

// Route membership lives in the TOML that the manager atomically writes just
// before this call. The legacy PUT body has no native-egress map.
func TestManagedMTProtoHotReloadPreservesNativeRoutes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		managed      bool
		method, path string
	}{
		{"managed", true, http.MethodPost, "/reload"},
		{"legacy", false, http.MethodPut, "/secrets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("sidecar API got %s %s or incorrect authentication", r.Method, r.URL.Path)
					http.Error(w, "unsupported", http.StatusBadRequest)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || tc.managed && len(body) != 0 || !tc.managed && !strings.Contains(string(body), `"secrets"`) {
					t.Errorf("incorrect secret reload request")
				}
			}))
			defer s.Close()
			inst := Instance{ClientEgress: tc.managed, DirectSecrets: []string{"native"}, Secrets: []SecretEntry{{Name: "native", Secret: "one"}}}
			if !applySecrets(s.Listener.Addr().(*net.TCPAddr).Port, "test-token", inst) {
				t.Fatal("sidecar rejected the live update")
			}
		})
	}
}
