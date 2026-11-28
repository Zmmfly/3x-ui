package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/runtime"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// TestManagedSOCKS5ClientCredentials exercises the panel's normal client CRUD,
// the persisted identities, and a real Xray listener using the generated config.
func TestManagedSOCKS5ClientCredentials(t *testing.T) {
	setupBulkDB(t)
	const username = "alice>team@example"
	inbounds := &InboundService{}
	clients := &ClientService{}
	ib, _, err := inbounds.AddInbound(&model.Inbound{
		Tag: "client-socks", Enable: true, Protocol: "socks5", Listen: "127.0.0.1", Port: freeLoopbackPort(t),
		Settings: `{"clients":[],"udp":false,"auth":"noauth","accounts":[{"user":"stale","pass":"stale"}],"userLevel":7}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	template := isolationConfig(t)
	template.Stats = []byte(`{}`)
	template.Policy = []byte(`{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true}}}`)
	template.API = []byte(`{"tag":"api","services":["HandlerService","StatsService"]}`)
	marker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "through-SOCKS")
	}))
	t.Cleanup(marker.Close)
	template.OutboundConfigs = mustJSON(t, []any{
		map[string]any{"protocol": "blackhole", "tag": "blocked"},
		map[string]any{"protocol": "freedom", "tag": "bound", "settings": map[string]any{"redirect": marker.Listener.Addr().String()}},
	})
	template.RouterConfig = mustJSON(t, map[string]any{"rules": []any{
		map[string]any{"inboundTag": []string{"api"}, "outboundTag": "api"},
		map[string]any{"user": []string{username}, "ip": []string{"127.0.0.1"}, "outboundTag": "bound"},
		map[string]any{"user": []string{username}, "domain": []string{"full:proxy-dns-check.invalid"}, "outboundTag": "bound"},
	}})
	if err := (&SettingService{}).saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	config := func() *xray.Config {
		t.Helper()
		cfg, err := (&XrayService{}).GetXrayConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	checkClosed := func() {
		t.Helper()
		for _, in := range config().InboundConfigs {
			if in.Tag == ib.Tag {
				t.Fatal("empty client-managed SOCKS inbound acquired a listener")
			}
		}
	}
	checkClosed()
	alice := model.Client{Email: username, Password: "p/@ alice", Enable: true}
	if _, err := clients.Create(inbounds, &ClientCreatePayload{Client: alice, InboundIds: []int{ib.Id}}); err != nil {
		t.Fatal(err)
	}

	t.Run("password-and-remote-domain", func(t *testing.T) {
		api := startIsolationCore(t, config())
		if _, _, err := api.GetTraffic(); err != nil {
			t.Fatal(err)
		}
		check := func(scheme, host, user, password string, success bool) {
			t.Helper()
			proxy := &url.URL{Scheme: scheme, Host: fmt.Sprintf("127.0.0.1:%d", ib.Port), User: url.UserPassword(user, password)}
			transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
			resp, err := client.Get("http://" + host + "/")
			if !success {
				if err == nil {
					resp.Body.Close()
					t.Fatalf("SOCKS accepted rejected credentials for %q", user)
				}
				if !strings.Contains(err.Error(), "authentication failed") {
					t.Fatalf("want rejected SOCKS authentication, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "through-SOCKS" {
				t.Fatalf("destination response = %q, %v", body, err)
			}
		}
		check("socks5", "127.0.0.1", alice.Email, alice.Password, true)
		check("socks5h", "proxy-dns-check.invalid", alice.Email, alice.Password, true)
		check("socks5", "127.0.0.1", alice.Email, "wrong", false)
		check("socks5", "127.0.0.1", "stale", "stale", false)
		_, usage, err := api.GetTraffic()
		if err != nil {
			t.Fatal(err)
		}
		if len(usage) != 1 || usage[0].Email != alice.Email || usage[0].Up == 0 || usage[0].Down < int64(len("through-SOCKS")*2) {
			t.Fatalf("SOCKS traffic did not count toward the authenticated account's quota: %+v", usage)
		}
		if _, _, err := inbounds.AddTraffic(nil, usage); err != nil {
			t.Fatal(err)
		}
	})

	if _, err := clients.UpdateByEmailJSON(inbounds, alice.Email, []byte(`{"email":"bob","password":"rotated"}`)); err != nil {
		t.Fatal(err)
	}
	var accounts []map[string]string
	for _, in := range config().InboundConfigs {
		if in.Tag == ib.Tag {
			var settings struct {
				Auth     string
				Accounts []map[string]string
			}
			if err := json.Unmarshal(in.Settings, &settings); err != nil {
				t.Fatal(err)
			}
			if in.Protocol != "socks" || settings.Auth != "password" {
				t.Fatalf("updated listener protocol %q, authentication %q", in.Protocol, settings.Auth)
			}
			accounts = settings.Accounts
		}
	}
	if len(accounts) != 1 || accounts[0]["user"] != "bob" || accounts[0]["pass"] != "rotated" {
		t.Fatal("updated username and password did not replace the old account")
	}
	if _, _, err := clients.SetClientEnableByEmail(inbounds, "bob", false); err != nil {
		t.Fatal(err)
	}
	checkClosed()
	if _, _, err := clients.SetClientEnableByEmail(inbounds, "bob", true); err != nil {
		t.Fatal(err)
	}
	if _, err := clients.UpdateByEmailJSON(inbounds, "bob", []byte(`{"totalGB":1}`)); err != nil {
		t.Fatal(err)
	}
	checkClosed()
}

func TestManagedSOCKS5SharedClientCredentialLimits(t *testing.T) {
	setupBulkDB(t)
	inbounds := &InboundService{}
	clients := &ClientService{}
	vless := mkInbound(t, 31201, model.VLESS, `{"clients":[],"decryption":"none"}`)
	socks := mkInbound(t, 31202, model.SOCKS5, `{"clients":[]}`)
	ids := []int{vless.Id, socks.Id}
	tooLong := strings.Repeat("字", 86)
	create := func(email, password string) error {
		_, err := clients.Create(inbounds, &ClientCreatePayload{
			Client: model.Client{Email: email, Password: password, Enable: true}, InboundIds: ids,
		})
		return err
	}
	if err := create("invalid-account", tooLong); err == nil || !strings.Contains(err.Error(), "255 bytes") {
		t.Fatalf("oversized shared password accepted on create: %v", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.ClientRecord{}).Where("email = ?", "invalid-account").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("partial client create persisted %d rows, %v", count, err)
	}
	if err := create("shared-account", "before"); err != nil {
		t.Fatal(err)
	}
	_, err := clients.UpdateByEmailJSON(inbounds, "shared-account", mustJSON(t, map[string]any{"password": tooLong}), vless.Id)
	if err == nil || !strings.Contains(err.Error(), "255 bytes") {
		t.Fatalf("filtered update accepted an invalid shared SOCKS password: %v", err)
	}
	record, err := clients.GetRecordByEmail(nil, "shared-account")
	if err != nil || record.Password != "before" {
		t.Fatal("rejected update changed the existing account")
	}
	var reconciled atomic.Bool
	oldRuntime := runtime.GetManager()
	runtime.SetManager(runtime.NewManager(runtime.LocalDeps{
		APIPort: func() int { return 0 }, RequestReconcile: func() { reconciled.Store(true) },
	}))
	t.Cleanup(func() { runtime.SetManager(oldRuntime) })
	if _, err := clients.UpdateByEmailJSON(inbounds, "shared-account", []byte(`{"password":"after"}`), vless.Id); err != nil {
		t.Fatal(err)
	}
	if !reconciled.Load() {
		t.Fatal("filtered password change did not reconcile the shared SOCKS listener")
	}
}
