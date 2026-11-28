package service

import (
	"encoding/json"
	"math"
	"slices"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestKernelAWGActivatesOnlyAssignedLocalAndManagedPeers(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	ib := mkInbound(t, 33197, model.AmneziaWG, kernelAWGSettings([]model.Client{
		{Email: "one", PublicKey: "key1", AllowedIPs: []string{"10.8.1.2/32"}, Enable: true},
		{Email: "two", PublicKey: "key2", AllowedIPs: []string{"10.8.1.3/32"}, Enable: true},
	}))
	check := func(want ...string) {
		t.Helper()
		instances, err := (&InboundService{}).DesiredAmneziaWGInstances()
		if err != nil || len(instances) != 1 {
			t.Fatalf("desired kernel inbounds: %v %v", len(instances), err)
		}
		active := func(inst amneziawg.Instance) []string {
			var got []string
			for _, p := range inst.Peers {
				if p.RouteThroughXray {
					got = append(got, p.Email)
				}
			}
			return got
		}
		if got := active(instances[0]); !slices.Equal(want, got) {
			t.Fatalf("periodic policy %v, want %v", got, want)
		}
		payload, err := (&InboundService{}).buildInboundForLocalRuntime(db, ib)
		if err != nil {
			t.Fatal(err)
		}
		push, _ := amneziawg.InstanceFromInbound(payload)
		if got := active(push); !slices.Equal(want, got) {
			t.Fatalf("immediate policy %v, want %v", got, want)
		}
		cfg := &xray.Config{
			Policy:         []byte(`{"levels":{"4294967295":{"statsUserUplink":true}}}`),
			InboundConfigs: []xray.InboundConfig{{Tag: "claims-first-port", Port: 40000 + ib.Id%22000}},
		}
		if err = injectAmneziawgnetSocks(cfg, []*model.Inbound{payload}, true); err != nil {
			t.Fatal(err)
		}
		if len(want) == 0 {
			if len(cfg.InboundConfigs) != 1 {
				t.Fatal("idle kernel inbound created a relay")
			}
			return
		}
		if len(cfg.InboundConfigs) != 2 {
			t.Fatal("expected kernel relay")
		}
		r := cfg.InboundConfigs[1]
		if r.Port == cfg.InboundConfigs[0].Port || r.Tag != ib.Tag || r.Protocol != "socks" || string(r.Listen) != `"127.0.0.1"` {
			t.Fatalf("relay collision or misconfiguration: %s %d", r.Tag, r.Port)
		}
		var settings struct {
			Auth      string
			UDP       bool
			UserLevel uint32
			Accounts  []struct{ User, Pass string }
		}
		if err := json.Unmarshal(r.Settings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings.Auth != "password" || !settings.UDP || settings.UserLevel != math.MaxUint32-1 || len(settings.Accounts) != len(want) {
			t.Fatal("kernel relay authentication or quota policy differs")
		}
		for i, a := range settings.Accounts {
			if a.User != want[i] || a.Pass != amneziawgnet.KernelSocksPassword(ib.Id) {
				t.Fatal("kernel relay uses wrong identity or credential")
			}
		}
	}
	check()
	rec := model.ClientRecord{Email: "one", Enable: true, OutboundTag: "xui-pool-17"}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ClientInbound{ClientId: rec.Id, InboundId: ib.Id}).Error; err != nil {
		t.Fatal(err)
	}
	check("one")
	managed := model.NodeClientEgress{Channel: "00000000-0000-4000-8000-000000000017", Routes: `[{"inbound":"` + ib.Tag + `","user":"two","id":"00000000-0000-4000-8000-000000000018"}]`}
	if err := db.Create(&managed).Error; err != nil {
		t.Fatal(err)
	}
	check("one", "two")
	if err := db.Model(&rec).Update("outbound_tag", "").Error; err != nil {
		t.Fatal(err)
	}
	check("two")
	if err := db.Model(&managed).Update("routes", `[{"inbound":"`+ib.Tag+`","id":"00000000-0000-4000-8000-000000000018"}]`).Error; err != nil {
		t.Fatal(err)
	}
	check("one", "two")
	if err := db.Delete(&managed).Error; err != nil {
		t.Fatal(err)
	}
	check()
	if err := (&SettingService{}).saveSetting("defaultOutboundTag", "xui-pool-17"); err != nil {
		t.Fatal(err)
	}
	check("one", "two")
}
