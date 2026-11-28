package service

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
)

func TestMtprotoClientBridgeCarriesActiveSecretNames(t *testing.T) {
	cfg := egressTestConfig()
	ib := mtprotoInbound("telegram-443", `{"routeThroughXray":false}`)
	inst := mtproto.Instance{
		Id: 29, ClientEgress: true, RouteThroughXray: true, XrayRoutePort: 51111,
		Secrets: []mtproto.SecretEntry{{Name: "one@example.test"}, {Name: "two@example.test"}},
	}
	if err := addMtprotoEgress(cfg, ib, &inst, 19, false); err != nil {
		t.Fatal(err)
	}
	if len(cfg.InboundConfigs) != 2 {
		t.Fatalf("managed bridge missing for inbound %q", ib.Tag)
	}
	bridge := cfg.InboundConfigs[1]
	if bridge.Tag != ib.Tag || bridge.Port != inst.XrayRoutePort || string(bridge.Listen) != `"127.0.0.1"` || bridge.Protocol != "socks" {
		t.Fatalf("unexpected MTProto bridge tag %q, port %d", bridge.Tag, bridge.Port)
	}
	var auth struct {
		Auth      string
		UserLevel uint32
		UDP       bool
		Accounts  []struct{ User, Pass string }
	}
	if err := json.Unmarshal(bridge.Settings, &auth); err != nil {
		t.Fatal(err)
	}
	if auth.Auth != "password" || auth.UserLevel != 19 || auth.UDP || len(auth.Accounts) != 3 {
		t.Fatalf("bridge did not enforce authentication and native accounting")
	}
	users := make(map[string]bool)
	for _, a := range auth.Accounts {
		if a.Pass != mtproto.RelayPassword(inst.Id) {
			t.Fatal("bridge and sidecar credentials differ")
		}
		users[a.User] = true
	}
	for _, secret := range inst.Secrets {
		if !users[secret.Name] {
			t.Fatal("missing account", secret.Name)
		}
	}
}

func TestMtprotoMissingFallbackOnlyDropsInheritingAccounts(t *testing.T) {
	cfg := egressTestConfig()
	ib := mtprotoInbound("telegram-443", `{"routeThroughXray":true,"routeXrayPort":33339,"outboundTag":"gone"}`)
	inst := mtproto.Instance{
		Id: 29, ClientEgress: true, RouteThroughXray: true, XrayRoutePort: 51111,
		Secrets: []mtproto.SecretEntry{{Name: "pinned"}, {Name: "regexp:.*"}}, InheritedSecrets: []string{"regexp:.*"},
	}
	if err := addMtprotoEgress(cfg, ib, &inst, 19, false); err != nil {
		t.Fatal(err)
	}
	var rules struct {
		Rules []struct {
			User        []string
			OutboundTag string
		}
	}
	if err := json.Unmarshal(cfg.RouterConfig, &rules); err != nil {
		t.Fatal(err)
	}
	if len(cfg.InboundConfigs) != 2 || len(rules.Rules) != 2 {
		t.Fatal("an unavailable inherited route removed the bridge used by the assigned client")
	}
	rule := rules.Rules[0]
	if !slices.Contains(rule.User, `regexp:^regexp:\.\*$`) || slices.Contains(rule.User, "pinned") || len(rule.User) != 2 {
		t.Fatalf("MTProto fallback leaked outside its inherited accounts: %v", rule.User)
	}
	var outbounds []struct{ Tag, Protocol string }
	if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(outbounds, func(ob struct{ Tag, Protocol string }) bool {
		return ob.Tag == rule.OutboundTag && ob.Protocol == "blackhole"
	}) {
		t.Fatal("missing MTProto fallback does not fail closed")
	}
}

func TestMTProtoRouteUsesSameIdentityAsBridge(t *testing.T) {
	setupBulkDB(t)
	const name = ".xui-mtg-control"
	cfg := egressTestConfig()
	if err := (&SettingService{}).saveSetting("xrayTemplateConfig", string(mustJSON(t, cfg))); err != nil {
		t.Fatal(err)
	}
	clients := []model.Client{{Email: name, Secret: model.GenerateFakeTLSSecret("front.example"), Enable: true}}
	inbounds := &InboundService{}
	ib, _, err := inbounds.AddInbound(&model.Inbound{
		Enable: true, Listen: "127.0.0.1", Port: freeLoopbackPort(t), Tag: "telegram",
		Protocol: model.MTProto, Settings: string(mustJSON(t, map[string]any{"clients": clients})),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertRoute := func(t *testing.T, wantExit string) {
		t.Helper()
		config := egressTestConfig()
		if err := injectClientEgress(config, []*model.Inbound{ib}, config.RouterConfig); err != nil {
			t.Fatal(err)
		}
		var routing struct {
			Rules []struct {
				User        []string
				OutboundTag string
			}
		}
		if err := json.Unmarshal(config.RouterConfig, &routing); err != nil {
			t.Fatal(err)
		}
		for _, rule := range routing.Rules {
			if rule.OutboundTag == wantExit && slices.Equal(rule.User, []string{mtproto.RelayUsername(name)}) {
				return
			}
		}
		t.Fatalf("exit %q did not match the authenticated MTProto bridge identity: %s", wantExit, config.RouterConfig)
	}
	t.Run("local", func(t *testing.T) {
		if _, err := (&ClientService{}).UpdateByEmailJSON(inbounds, name, []byte(`{"outboundTag":"warp"}`)); err != nil {
			t.Fatal(err)
		}
		assertRoute(t, "warp")
	})
	t.Run("managed", func(t *testing.T) {
		if _, err := (&ClientService{}).UpdateByEmailJSON(inbounds, name, []byte(`{"outboundTag":""}`)); err != nil {
			t.Fatal(err)
		}
		const channel = "8cdd4f69-97fb-46dc-b0dc-f6a5a50b1964"
		route := nodeegress.Route{Inbound: ib.Tag, User: name, ID: "e3e81ea9-e147-4aa3-9888-e5c85cee3630"}
		if err := SaveNodeClientEgress(nodeegress.Policy{Channel: channel, Routes: []nodeegress.Route{route}}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := SaveNodeClientEgress(nodeegress.Policy{Channel: channel}); err != nil {
				t.Error(err)
			}
		})
		assertRoute(t, relayAlias(route.ID))
	})
}
