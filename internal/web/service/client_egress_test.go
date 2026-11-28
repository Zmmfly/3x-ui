package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestClientOutboundBindingLive(t *testing.T) {
	setupBulkDB(t)
	previousFlag := isNeedXrayReconcile.Load()
	t.Cleanup(func() { isNeedXrayReconcile.Store(previousFlag) })
	settings := &SettingService{}
	xraySvc := &XrayService{}
	clients := &ClientService{}
	inbounds := &InboundService{}

	marker := func(tag string) map[string]any {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tag) }))
		t.Cleanup(server.Close)
		return map[string]any{"tag": tag, "protocol": "freedom", "settings": map[string]any{"redirect": strings.TrimPrefix(server.URL, "http://")}}
	}
	apiPort := freeLoopbackPort(t)
	template := balancerTestConfig{}.build(t, apiPort)
	template.Policy = []byte("{}")
	template.Stats = []byte("{}")
	template.OutboundConfigs = mustJSON(t, []any{marker("legacy"), marker("manual"), map[string]string{"tag": "deny", "protocol": "blackhole"}})
	template.RouterConfig = mustJSON(t, map[string]any{"rules": []any{
		map[string]any{"inboundTag": []string{"api"}, "outboundTag": "api"},
		map[string]any{"port": "1234", "outboundTag": "legacy"},
		map[string]any{"port": "4444", "outboundTag": "deny"},
		map[string]any{"network": "tcp,udp", "outboundTag": "legacy"},
	}})
	if err := settings.saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	sub := model.OutboundSubscription{Enabled: true, AllowPrivate: true, LastFetchedOutbounds: string(mustJSON(t, []any{marker("sub-node")}))}
	if err := database.GetDB().Create(&sub).Error; err != nil {
		t.Fatal(err)
	}

	const owner = "regexp:.*"
	listener := func() *model.Inbound {
		t.Helper()
		ib := mkInbound(t, freeLoopbackPort(t), model.Mixed, string(mustJSON(t, map[string]any{
			"auth": "password", "accounts": []any{map[string]string{"user": owner, "pass": "pass"}, map[string]string{"user": "una", "pass": "pass"}},
		})))
		if err := database.GetDB().Model(ib).Update("listen", "127.0.0.1").Error; err != nil {
			t.Fatal(err)
		}
		return ib
	}
	// A managed SOCKS5 listener and a legacy mixed listener may have the same
	// username. Only a linked panel account should acquire its explicit route.
	ib := mkInbound(t, freeLoopbackPort(t), model.SOCKS5, `{"clients":[]}`)
	if err := database.GetDB().Model(ib).Update("listen", "127.0.0.1").Error; err != nil {
		t.Fatal(err)
	}
	legacy := listener()
	for _, client := range []model.Client{
		{ID: "11111111-1111-4111-8111-111111111111", Email: owner, Password: "pass", Enable: true, OutboundTag: new("sub-node")},
		{ID: "22222222-2222-4222-8222-222222222222", Email: "una", Password: "pass", Enable: true},
	} {
		if _, err := clients.Create(inbounds, &ClientCreatePayload{Client: client, InboundIds: []int{ib.Id}}); err != nil {
			t.Fatal(err)
		}
	}
	saveDefault := func(tag *string) {
		t.Helper()
		all, err := settings.GetAllSetting()
		if err != nil {
			t.Fatal(err)
		}
		all.DefaultOutboundTag = tag
		if err := settings.UpdateAllSetting(all, SecretClears{}); err != nil {
			t.Fatal(err)
		}
	}
	saveDefault(new("manual"))
	saveDefault(nil) // settings writes from older clients retain the configured exit
	config := func() *xray.Config {
		t.Helper()
		cfg, err := xraySvc.GetXrayConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	api := startIsolationCore(t, config())
	reload := func() {
		t.Helper()
		if err := api.ApplyRoutingConfig(config().RouterConfig); err != nil {
			t.Fatal(err)
		}
	}
	probe := func(ib *model.Inbound, user string, destPort int, want string) {
		t.Helper()
		upstream := &url.URL{Scheme: "socks5h", Host: fmt.Sprintf("127.0.0.1:%d", ib.Port), User: url.UserPassword(user, "pass")}
		transport := &http.Transport{Proxy: http.ProxyURL(upstream), DisableKeepAlives: true}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
		response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", destPort))
		if err != nil {
			if want == "" {
				return
			}
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || want == "" || string(body) != want {
			t.Fatalf("route for %q to port %d = %q (%v), want %q", user, destPort, body, err, want)
		}
	}
	update := func(payload string) {
		t.Helper()
		if _, err := clients.UpdateByEmailJSON(inbounds, owner, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	probe(ib, owner, 1234, "sub-node")
	probe(ib, "una", 1234, "manual")
	probe(ib, owner, 4444, "")
	probe(ib, owner, 8080, "sub-node")
	probe(legacy, owner, 1234, "manual")
	if _, err := clients.AttachByEmail(inbounds, owner, []int{legacy.Id}); err != nil {
		t.Fatal(err)
	}
	reload()
	probe(legacy, owner, 1234, "sub-node")
	if _, err := clients.DetachByEmail(inbounds, legacy.Id, owner); err != nil {
		t.Fatal(err)
	}
	reload()
	probe(legacy, owner, 1234, "manual")
	update("{\"comment\":\"older client\"}")
	reload()
	probe(ib, owner, 1234, "sub-node")

	if err := database.GetDB().Delete(&sub).Error; err != nil {
		t.Fatal(err)
	}
	reload()
	probe(ib, owner, 1234, "")
	sub.Id = 0
	if err := database.GetDB().Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	reload()
	probe(ib, owner, 1234, "sub-node")
	update("{\"outboundTag\":\"\"}")
	reload()
	probe(ib, owner, 1234, "manual")
	saveDefault(new(""))
	reload()
	probe(ib, "una", 1234, "legacy")
	probe(ib, owner, 1234, "legacy")

	reloadAccount := func() {
		t.Helper()
		cfg := config()
		for _, handler := range cfg.InboundConfigs {
			if handler.Tag != ib.Tag {
				continue
			}
			if err := api.DelInbound(handler.Tag); err != nil {
				t.Fatal(err)
			}
			if err := api.AddInbound(mustJSON(t, handler)); err != nil {
				t.Fatal(err)
			}
			if err := api.ApplyRoutingConfig(cfg.RouterConfig); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatalf("missing managed SOCKS5 listener %s", ib.Tag)
	}
	update(`{"outboundTag":"sub-node","email":"renamed"}`)
	reloadAccount()
	probe(ib, owner, 1234, "")
	probe(ib, "renamed", 1234, "sub-node")
	if _, err := clients.DeleteByEmail(inbounds, "renamed", false); err != nil {
		t.Fatal(err)
	}
	reloadAccount()
	probe(ib, "renamed", 1234, "")
	probe(ib, "una", 1234, "legacy")
}

func TestClientEgressLuaRejectionKeepsRunningCore(t *testing.T) {
	setupBulkDB(t)
	restore := isNeedXrayReconcile.Load()
	t.Cleanup(func() { isNeedXrayReconcile.Store(restore) })
	svc := &SettingService{}
	process, port := startBalancerTestXray(t, balancerTestConfig{outbounds: allBalancerTestOutbounds})
	ib := mkInbound(t, freeLoopbackPort(t), model.Mixed, "{}")
	if err := (&ClientService{}).SyncInbound(nil, ib.Id, []model.Client{{Email: "bound", Enable: true, OutboundTag: new("chosen")}}); err != nil {
		t.Fatal(err)
	}
	candidate := *process.GetConfig()
	candidate.Policy, candidate.Stats = []byte("{}"), []byte("{}")
	candidate.RouterConfig = []byte(`{"script":"return 'manual'"}`)
	if err := svc.saveSetting("xrayTemplateConfig", string(mustJSON(t, candidate))); err != nil {
		t.Fatal(err)
	}
	clients := &ClientService{}
	if _, err := clients.UpdateByEmailJSON(&InboundService{}, "bound", []byte(`{"outboundTag":"another"}`)); err == nil || !strings.Contains(err.Error(), "routing script") {
		t.Fatalf("binding update accepted an active Lua router: %v", err)
	}
	if row, err := clients.GetRecordByEmail(nil, "bound"); err != nil || row.OutboundTag != "chosen" {
		t.Fatalf("rejected binding changed: %v %v", row, err)
	}
	all, err := svc.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	all.DefaultOutboundTag = new("another")
	if err := svc.UpdateAllSetting(all, SecretClears{}); err == nil || !strings.Contains(err.Error(), "routing script") {
		t.Fatalf("default update accepted an active Lua router: %v", err)
	}
	if got, err := svc.GetDefaultOutboundTag(); err != nil || got != "" {
		t.Fatalf("rejected default changed: %q %v", got, err)
	}
	for _, force := range []bool{false, true} {
		err := (&XrayService{}).RestartXray(force)
		if err == nil || !strings.Contains(err.Error(), "routing script") || process != currentXrayProcess() || !process.IsRunning() {
			t.Fatalf("rejected standalone Lua candidate changed the running process: %v", err)
		}
		if _, err := liveBalancerInfo(process, "b1"); err != nil {
			t.Fatalf("previous Xray on port %d stopped handling requests: %v", port, err)
		}
	}
}

func TestClientEgressSnapshotCannotRestoreAnOlderBinding(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	ib := mkInbound(t, freeLoopbackPort(t), model.VLESS, "{}")
	client := model.Client{Email: "alice", ID: "11111111-1111-4111-8111-111111111111", Enable: true, OutboundTag: new("previous")}
	svc := &ClientService{}
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{client}); err != nil {
		t.Fatal(err)
	}

	// Interleave an explicit binding edit between the snapshot's SELECT and
	// Save, exactly when a PostgreSQL read-committed transaction can observe it.
	injected := false
	const callback = "test:change-client-binding"
	if err := db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		rec, ok := tx.Statement.Dest.(*model.ClientRecord)
		if !injected && ok && rec.Email == client.Email {
			injected = true
			if err := tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE clients SET outbound_tag = ? WHERE id = ?", "updated", rec.Id).Error; err != nil {
				_ = tx.AddError(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	client.Comment = "new quota note"
	client.UpdatedAt = time.Now().UnixMilli()
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{client}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetRecordByEmail(nil, client.Email)
	if err != nil {
		t.Fatal(err)
	}
	if !injected || got.OutboundTag != "updated" || got.Comment != client.Comment {
		t.Fatalf("intervening edit %v, persisted outbound %q, comment %q", injected, got.OutboundTag, got.Comment)
	}
}

func TestRejectedRoutingReloadKeepsServingPreviousPolicy(t *testing.T) {
	previous := isNeedXrayReconcile.Load()
	t.Cleanup(func() { isNeedXrayReconcile.Store(previous) })
	cfg := balancerTestConfig{outbounds: allBalancerTestOutbounds}.build(t, freeLoopbackPort(t))
	_, process, _ := localRuntimeOnCore(t, cfg)
	previousRoute, err := routeFor(process, 7777)
	if err != nil || previousRoute == "" {
		t.Fatalf("initial route %q: %v", previousRoute, err)
	}
	candidate := *cfg
	candidate.RouterConfig = []byte(`{"domainStrategy":"AsIs","rules":[{"network":"tcp","balancerTag":"missing-balancer"}]}`)
	applied, err := (&XrayService{}).tryHotApply(process, &candidate)
	if applied || err == nil || !strings.Contains(err.Error(), "missing-balancer") || process.GetConfig() != cfg {
		t.Fatalf("candidate replaced the old config or requested a restart: %t %v", applied, err)
	}
	if rule, err := routeFor(process, 7777); err != nil || !strings.HasPrefix(rule, "proxy-") {
		t.Fatalf("original balancer stopped serving: %q %v", rule, err)
	}
}
