package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

type formEditNode struct {
	fakeNodeRuntime
	beforeUpdate func()
}

func (*formEditNode) CheckClientEgress(context.Context) error { return nil }

func (n *formEditNode) UpdateUser(ctx context.Context, ib *model.Inbound, email string, client model.Client) error {
	if n.beforeUpdate != nil {
		n.beforeUpdate()
	}
	return n.fakeNodeRuntime.UpdateUser(ctx, ib, email, client)
}

func TestUnchangedClientFormSkipsEgressAndRetriesFailedWithdrawal(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	manager := useTestRuntimeManager(t)
	node := model.Node{Name: "forms", Address: "127.0.0.1", Port: 2096, ApiToken: "local-fixture", Enable: true, Status: "online"}
	if err := db.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	remote := &formEditNode{}
	manager.SetRuntimeOverride(node.Id, remote)
	client := model.Client{Email: "forms-account", ID: uuid.NewString(), Enable: true}
	ordinary := model.Client{Email: "other-form-account", ID: uuid.NewString(), Enable: true}
	fixtureClients := []model.Client{client, ordinary}
	ib := model.Inbound{NodeID: &node.Id, Protocol: model.VLESS, Enable: true, Tag: "forms", Port: 58314, Settings: string(mustJSON(t, map[string]any{"clients": fixtureClients, "decryption": "none"})), StreamSettings: `{}`, Sniffing: `{}`}
	if err := db.Create(&ib).Error; err != nil {
		t.Fatal(err)
	}
	clients := &ClientService{}
	if err := clients.SyncInbound(nil, ib.Id, fixtureClients); err != nil {
		t.Fatal(err)
	}
	edit := func(email, body string) error {
		_, err := clients.UpdateByEmailJSON(&InboundService{}, email, []byte(body))
		return err
	}
	noApply := func(email, body string) {
		t.Helper()
		isNeedXrayReconcile.Store(false)
		if err := edit(email, body); err != nil || isNeedXrayReconcile.Load() {
			t.Fatalf("unchanged form requested egress application: %v, core reconcile=%t", err, isNeedXrayReconcile.Load())
		}
	}
	original := isNeedXrayReconcile.Load()
	t.Cleanup(func() { isNeedXrayReconcile.Store(original) })
	noApply(client.Email, `{"comment":"ordinary note","outboundTag":""}`)
	ordinaryRecord, err := clients.GetRecordByEmail(nil, client.Email)
	if err != nil || ordinaryRecord.Comment != "ordinary note" {
		t.Fatalf("ordinary remote edit did not persist the comment: %+v, %v", ordinaryRecord, err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", client.Email).UpdateColumn("outbound_tag", "direct").Error; err != nil {
		t.Fatal(err)
	}
	noApply(client.Email, `{"comment":"bound note","outboundTag":"direct"}`)
	withdraw := `{"outboundTag":""}`
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var first sync.Once
	remote.beforeUpdate = func() { first.Do(func() { close(entered); <-release }) }
	completed := make(chan error, 2)
	go func() { completed <- edit(client.Email, withdraw) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first form edit did not reach the satellite")
	}
	go func() { completed <- edit(client.Email, withdraw) }()
	// Wait until the second edit has claimed the same client, while the first
	// write is still inside the ordinary satellite RPC.
	deadline := time.Now().Add(2 * time.Second)
	for {
		clientEgressEdits.Lock()
		waiting := clientEgressEdits.clients[ordinaryRecord.Id].users
		clientEgressEdits.Unlock()
		if waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("overlapping form edits were not tracked together")
		}
		time.Sleep(time.Millisecond)
	}
	unblock()
	for range 2 {
		if err := <-completed; err == nil || !strings.Contains(err.Error(), "cannot publish client egress") {
			t.Fatalf("overlapping withdrawal did not report the unavailable satellite runtime: %v", err)
		}
	}
	remote.beforeUpdate = nil
	noApply(ordinary.Email, `{"comment":"unrelated note","outboundTag":""}`)
	record, err := clients.GetRecordByEmail(nil, client.Email)
	if err != nil || record.OutboundTag != "" {
		t.Fatalf("withdrawal was not committed: %+v, %v", record, err)
	}
	// Disable the remote listener to make the pending publication succeed, then
	// re-enable it. A further unchanged form must not publish again.
	if err := db.Model(&model.Inbound{}).Where("id = ?", ib.Id).UpdateColumn("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := edit(client.Email, withdraw); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Inbound{}).Where("id = ?", ib.Id).UpdateColumn("enable", true).Error; err != nil {
		t.Fatal(err)
	}
	noApply(client.Email, `{"comment":"recovered note","outboundTag":""}`)
	noApply(client.Email, `{"email":"renamed-unbound","outboundTag":""}`)
	if err := (&SettingService{}).saveSetting("defaultOutboundTag", "direct"); err != nil {
		t.Fatal(err)
	}
	noApply("renamed-unbound", `{"comment":"inherited route","outboundTag":""}`)
	if err := edit("renamed-unbound", `{"email":"renamed-inherited","outboundTag":""}`); err == nil || !strings.Contains(err.Error(), "cannot publish client egress") {
		t.Fatalf("renamed managed identity did not publish its inherited route: %v", err)
	}
	if err := db.Model(&model.Inbound{}).Where("id = ?", ib.Id).UpdateColumn("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := edit("renamed-inherited", `{"outboundTag":""}`); err != nil {
		t.Fatal(err)
	}
}
