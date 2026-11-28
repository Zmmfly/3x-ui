package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/web/entity"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

type legacyClientEgressNode struct{ fakeNodeRuntime }

func (*legacyClientEgressNode) CheckClientEgress(context.Context) error {
	return nodeegress.ErrUnsupported
}

func TestNodeClientEgressLegacyOptInKeepsStoredState(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	manager := useTestRuntimeManager(t)
	n := model.Node{Name: "old", Address: "127.0.0.1", Port: 2096, ApiToken: "token", Enable: true, Status: "online"}
	if err := db.Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	manager.SetRuntimeOverride(n.Id, &legacyClientEgressNode{})
	ib := model.Inbound{NodeID: &n.Id, Protocol: model.VLESS, Enable: true, Tag: "in-old", Port: 58194, Settings: `{"decryption":"none","clients":[]}`, StreamSettings: `{}`, Sniffing: `{}`}
	if err := db.Create(&ib).Error; err != nil {
		t.Fatal(err)
	}
	client := model.Client{Email: "legacy", Enable: true, ID: "2947e78a-b829-4518-8356-233fd406a962", OutboundTag: new("pool")}
	if _, err := (&ClientService{}).Create(&InboundService{}, &ClientCreatePayload{Client: client, InboundIds: []int{ib.Id}}); !errors.Is(err, nodeegress.ErrUnsupported) {
		t.Fatalf("create legacy bound client: %v", err)
	}
	var count int64
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", client.Email).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("capability denial left a client: %d %v", count, err)
	}
	settings := &SettingService{}
	if err := settings.UpdateAllSetting(&entity.AllSetting{DefaultOutboundTag: new("pool")}, SecretClears{}); !errors.Is(err, nodeegress.ErrUnsupported) {
		t.Fatalf("set default on old nodes: %v", err)
	}
	if tag, err := settings.GetDefaultOutboundTag(); err != nil || tag != "" {
		t.Fatalf("changed stored default: %q %v", tag, err)
	}
}

// Broad selectors on a satellite may be used by unrelated local clients.
// Adding one remote-managed user must not put that private exit in the general
// load balancer or trigger health probes through the user's relay.
func TestNodeClientEgressPrivateHandlersStayOutsideTemplateSelectors(t *testing.T) {
	cfg := &xray.Config{
		RouterConfig: []byte(`{"balancers":[{"tag":"legacy","selector":[""]}]}`),
		Observatory:  []byte(`{"subjectSelector":["xui"]}`), BurstObservatory: []byte(`{"subjectSelector":[""]}`),
	}
	if err := protectMasterRelaySelectors(cfg, []string{"east", "xui-old"}); err != nil {
		t.Fatal(err)
	}
	var r struct{ Balancers []struct{ Selector []string } }
	var observer, burst struct{ SubjectSelector []string }
	if err := json.Unmarshal(cfg.RouterConfig, &r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cfg.Observatory, &observer); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cfg.BurstObservatory, &burst); err != nil {
		t.Fatal(err)
	}
	want := []string{"east", "xui-old"}
	if !slices.Equal(r.Balancers[0].Selector, want) || !slices.Equal(burst.SubjectSelector, want) || !slices.Equal(observer.SubjectSelector, []string{"xui-old"}) {
		t.Fatalf("legacy selections %v %v %v", r, observer, burst)
	}
}

func TestNodeClientEgressMasterRelayDoesNotMeterSatelliteUsersAgain(t *testing.T) {
	setupBulkDB(t)
	settings := &SettingService{}
	if err := settings.saveSetting("defaultOutboundTag", "exit"); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	node := model.Node{Name: "satellite", Enable: true, Address: "127.0.0.1", Port: 8083}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	ib := model.Inbound{NodeID: &node.Id, Tag: "client-listener", Enable: true, Protocol: model.VLESS, Port: 18478, Settings: `{"decryption":"none","clients":[]}`}
	if err := db.Create(&ib).Error; err != nil {
		t.Fatal(err)
	}
	cfg := &xray.Config{Policy: []byte(`{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true,"statsUserOnline":true}}}`)}
	if _, err := collectNodeClientEgress(cfg); err != nil {
		t.Fatal(err)
	}
	var auth struct{ Clients []struct{ Level uint32 } }
	if len(cfg.InboundConfigs) != 1 {
		t.Fatal("missing per-node relay inlet")
	}
	if err := json.Unmarshal(cfg.InboundConfigs[0].Settings, &auth); err != nil {
		t.Fatal(err)
	}
	var policy struct{ Levels map[uint32]map[string]bool }
	if err := json.Unmarshal(cfg.Policy, &policy); err != nil {
		t.Fatal(err)
	}
	if len(auth.Clients) != 1 {
		t.Fatal("missing master's default account")
	}
	level := auth.Clients[0].Level
	for _, stat := range []string{"statsUserUplink", "statsUserDownlink", "statsUserOnline"} {
		value, exists := policy.Levels[level][stat]
		if !exists || value || !policy.Levels[0][stat] {
			t.Fatalf("unexpected relay/ordinary %s: %v/%v", stat, value, policy.Levels[0][stat])
		}
	}
}

func TestRemovedNodeClientEgressRetriesCommittedGuard(t *testing.T) {
	setupBulkDB(t)
	channel := uuid.NewString()
	policy := nodeegress.Policy{Channel: channel, Routes: []nodeegress.Route{{Inbound: "awg", User: "alice", ID: uuid.NewString()}}}
	if err := saveNodeClientEgress(policy, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	policy.Routes = nil
	failed := errors.New("failed to apply sidecar guard")
	if err := saveNodeClientEgress(policy, func() error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("acknowledged failed removal: %v", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.NodeClientEgress{}).Where("channel = ?", channel).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("withdrawal not persisted before retry: %d, %v", count, err)
	}
	calls := 0
	for range 2 {
		if err := saveNodeClientEgress(policy, func() error { calls++; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("retry and deduplication applied the removed policy %d times", calls)
	}
}
