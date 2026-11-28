package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"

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
	var parsed conf.Config
	if err := json.Unmarshal(mustJSON(t, config()), &parsed); err != nil {
		t.Fatal(err)
	}
	built, err := parsed.Build()
	if err != nil {
		t.Fatal(err)
	}
	instance, err := core.New(built)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Close() })
	if err := instance.Start(); err != nil {
		t.Fatal(err)
	}
	api := &xray.XrayAPI{}
	if err := api.Init(apiPort); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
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
}
