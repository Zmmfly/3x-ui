package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/tuic"
)

func TestMtprotoClientEgressReservesPrivatePorts(t *testing.T) {
	setupConflictDB(t)
	db := database.GetDB()
	svc := &InboundService{}
	const manualPort = 37210
	settings := `{"clientEgress":true,"mtprotoClientEgressPort":37000,"clients":[{"email":"alice","secret":"` + mtprotoTestSecretA + `","enable":true}]}`
	seedInboundConflict(t, "automatic", "127.0.0.1", 37201, model.MTProto, "", settings)
	seedInboundConflict(t, "manual", "127.0.0.1", 37202, model.MTProto, "", `{"routeThroughXray":true,"routeXrayPort":37210,"clients":[{"email":"bob","secret":"`+mtprotoTestSecretB+`","enable":true}]}`)
	nodeID := 17
	seedInboundConflictNode(t, "remote", "", 37203, model.MTProto, "", settings, &nodeID)
	inbound := loadInboundByTag(t, "automatic")
	alice := model.Client{Email: "alice", Secret: mtprotoTestSecretA, Enable: true}
	if err := (&ClientService{}).SyncInbound(nil, inbound.Id, []model.Client{alice}); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]mtproto.Instance {
		t.Helper()
		instances, err := svc.DesiredMtprotoInstances()
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]mtproto.Instance{}
		for _, inst := range instances {
			result[inst.Tag] = inst
		}
		if len(result) != 2 || result["automatic"].Tag == "" || result["manual"].Tag == "" {
			t.Fatalf("wrong local MTProto instances: %v", result)
		}
		return result
	}
	setBinding := func(tag string) {
		t.Helper()
		if err := db.Model(&model.ClientRecord{}).Where("email = ?", alice.Email).UpdateColumn("outbound_tag", tag).Error; err != nil {
			t.Fatal(err)
		}
	}
	initial := read()
	if initial["automatic"].RouteThroughXray || initial["manual"].XrayRoutePort != manualPort {
		t.Fatal("unbound MTProto listeners lost their original routing")
	}
	setBinding("pool-first")
	bound := read()
	port := bound["automatic"].XrayRoutePort
	if !bound["automatic"].RouteThroughXray || port <= 0 || port == manualPort || port == 37000 || bound["manual"].XrayRoutePort != manualPort {
		t.Fatalf("bound account did not receive its own authenticated bridge: %v", bound)
	}
	if hit, err := svc.checkPortConflict(&model.Inbound{Listen: "127.0.0.1", Protocol: model.VLESS, Port: port}, 0); err != nil || hit == nil || hit.InboundID != inbound.Id {
		t.Fatalf("private port %d was available to a new public inbound: hit=%+v err=%v", port, hit, err)
	}
	ctx, err := svc.loadPortConflictContext(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hit := svc.checkForwardedPortsConflict(ctx, strconv.Itoa(port)); hit == "" {
		t.Fatal("a forwarded port can claim the private bridge")
	}
	if err := (&SettingService{}).saveSetting("defaultOutboundTag", "pool-default"); err != nil {
		t.Fatal(err)
	}
	setBinding("")
	withDefault := read()
	manualAuthPort := withDefault["manual"].XrayRoutePort
	if withDefault["automatic"].XrayRoutePort != port || manualAuthPort <= 0 || manualAuthPort == port || manualAuthPort == manualPort {
		t.Fatalf("default did not activate an independent authenticated bridge: %v", withDefault)
	}
	if err := (&SettingService{}).saveSetting("defaultOutboundTag", ""); err != nil {
		t.Fatal(err)
	}
	restored := read()
	if restored["automatic"].RouteThroughXray || restored["manual"].XrayRoutePort != manualPort {
		t.Fatal("clearing the exits did not restore native and legacy routing")
	}
	if got := loadInboundByTag(t, "automatic"); got.Settings != settings {
		t.Fatalf("private route projection altered the public settings: %s", got.Settings)
	}
	setBinding("pool-second")
	if got := read()["automatic"].XrayRoutePort; got != port {
		t.Fatalf("the existing private bridge moved from %d to %d", port, got)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}
	if err := database.InitDB(filepath.Join(os.Getenv("XUI_DB_FOLDER"), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	if got := read()["automatic"].XrayRoutePort; got != port {
		t.Fatalf("reopening the panel database moved the private bridge from %d to %d", port, got)
	}
	inbound.Protocol = model.Trojan
	inbound.Settings = `{"clients":[]}`
	if _, _, err := svc.UpdateInbound(inbound); err != nil {
		t.Fatal(err)
	}
	if loadInboundByTag(t, "automatic").MtprotoClientEgressPort != nil {
		t.Fatal("a protocol change left its former private bridge reserved")
	}
}

func TestMtprotoPortCannotBeClaimedByAnotherRelay(t *testing.T) {
	setupConflictDB(t)
	seedInboundConflict(t, "reserved", "127.0.0.1", 37251, model.MTProto, "", `{}`)
	reserved := loadInboundByTag(t, "reserved")
	db := database.GetDB()
	for _, candidate := range []struct {
		protocol model.Protocol
		portFor  func(int) int
	}{{model.AmneziaWG, amneziawgnet.SOCKSPortForInbound}, {model.TUIC, tuic.SOCKSPortForInbound}} {
		relay := &model.Inbound{Id: 123, Protocol: candidate.protocol, Port: 37252, Settings: `{}`}
		if err := db.Table("inbounds").Where("id = ?", reserved.Id).UpdateColumn("mtproto_client_egress_port", candidate.portFor(relay.Id)).Error; err != nil {
			t.Fatal(err)
		}
		if hit, err := checkPortConflictTx(db, relay, relay.Id); err != nil || hit == nil || hit.InboundID != reserved.Id {
			t.Fatalf("%s relay could take the MTProto bridge: hit=%v err=%v", relay.Protocol, hit, err)
		}
	}
}

func TestMtprotoMixedNativeAndAssignedSecrets(t *testing.T) {
	setupConflictDB(t)
	db := database.GetDB()
	svc := &InboundService{}
	clients := `"clients":[{"email":"alice","secret":"` + mtprotoTestSecretA + `","enable":true},{"email":"bob","secret":"` + mtprotoTestSecretB + `","enable":true,"adTag":"0123456789abcdef0123456789abcdef"}]`
	for i, name := range []string{"physical", "other"} {
		seedInboundConflict(t, name, "127.0.0.1", 37231+i, model.MTProto, "", `{`+clients+`}`)
	}
	seedInboundConflict(t, "legacy-routed", "127.0.0.1", 37233, model.MTProto, "", `{"routeThroughXray":true,"routeXrayPort":37234,`+clients+`}`)
	read := func() map[string]mtproto.Instance {
		t.Helper()
		instances, err := svc.DesiredMtprotoInstances()
		if err != nil {
			t.Fatal(err)
		}
		byTag := map[string]mtproto.Instance{}
		for _, inst := range instances {
			byTag[inst.Tag] = inst
		}
		return byTag
	}
	row := model.NodeClientEgress{Channel: "9dc6a611-bb9a-4e2a-9484-e30bd3138866", Routes: `[{"inbound":"physical","user":"alice","id":"56988d13-ed7f-4fea-9c95-8c1f9edba959"},{"inbound":"legacy-routed","user":"alice","id":"f2486c51-4d8f-4baa-82ca-1e981be2bfb7"}]`}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	assigned := read()
	if !assigned["physical"].ClientEgress || !assigned["physical"].NativeControl || !slices.Equal(assigned["physical"].DirectSecrets, []string{"bob"}) || assigned["other"].RouteThroughXray {
		t.Fatal("a master assignment did not preserve native access for its unbound peer and unrelated listener")
	}
	if !assigned["legacy-routed"].ClientEgress || assigned["legacy-routed"].NativeControl || len(assigned["legacy-routed"].DirectSecrets) != 0 {
		t.Fatal("a previously routed listener gained a direct account")
	}
	if !slices.Equal(assigned["legacy-routed"].InheritedSecrets, []string{"bob"}) || !slices.Equal(assigned["physical"].InheritedSecrets, []string{"bob"}) {
		t.Fatal("the previous inbound route could capture an account with an assigned exit")
	}
	row.Routes = `[{"inbound":"physical","id":"56988d13-ed7f-4fea-9c95-8c1f9edba959"}]`
	if err := db.Save(&row).Error; err != nil {
		t.Fatal(err)
	}
	if all := read()["physical"]; !all.ClientEgress || len(all.DirectSecrets) != 0 || len(all.InheritedSecrets) != 0 {
		t.Fatal("a managed default left a direct account on the satellite")
	}
	if err := db.Delete(&row).Error; err != nil {
		t.Fatal(err)
	}
	if read()["physical"].RouteThroughXray {
		t.Fatal("clearing the last assignment left the master-managed relay active")
	}
	physical := loadInboundByTag(t, "physical")
	if err := (&ClientService{}).SyncInbound(nil, physical.Id, []model.Client{{Email: "bob", Enable: true, Secret: mtprotoTestSecretB}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", "bob").UpdateColumn("outbound_tag", "pool").Error; err != nil {
		t.Fatal(err)
	}
	if local := read()["physical"]; !local.ClientEgress || !slices.Equal(local.DirectSecrets, []string{"alice"}) {
		t.Fatal("the local assignment did not preserve the unbound peer's native connection")
	}
}

func TestMtprotoEgressFailureStopsDirectWorker(t *testing.T) {
	setupConflictDB(t)
	db := database.GetDB()
	svc := &InboundService{}
	pidFile := installFakeMtg(t)
	mgr := mtproto.GetManager()
	t.Cleanup(mgr.StopAll)
	seedInboundConflict(t, "direct", "127.0.0.1", 37221, model.MTProto, "",
		`{"clients":[{"email":"alice","secret":"`+mtprotoTestSecretA+`","enable":true}]}`)
	seedInboundConflict(t, "unrelated", "127.0.0.1", 37222, model.MTProto, "",
		`{"clients":[{"email":"bob","secret":"`+mtprotoTestSecretB+`","enable":true}]}`)
	direct := loadInboundByTag(t, "direct")
	unrelated := loadInboundByTag(t, "unrelated")
	if err := (&ClientService{}).SyncInbound(nil, direct.Id, []model.Client{{Email: "alice", Secret: mtprotoTestSecretA, Enable: true}}); err != nil {
		t.Fatal(err)
	}
	configPath := func(id int) string {
		return filepath.Join(filepath.Dir(pidFile), "mtproto", fmt.Sprintf("mtg-%d.toml", id))
	}
	if _, err := svc.ReconcileMtprotoInstances(); err != nil {
		t.Fatal(err)
	}
	waitForSpawns(t, pidFile, 2)
	const cb = "mtproto_egress_query_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			_ = tx.AddError(errors.New("test settings read unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, pollErr := svc.ReconcileMtprotoInstances()
	if err := db.Callback().Query().Remove(cb); err != nil {
		t.Fatal(err)
	}
	if pollErr == nil {
		t.Fatal("a failed policy read was accepted")
	}
	for _, ib := range []*model.Inbound{direct, unrelated} {
		if _, err := os.Stat(configPath(ib.Id)); err != nil {
			t.Fatal("a failed scheduled policy read removed an existing service")
		}
	}
	if err := db.Exec("CREATE TRIGGER reject_reservation BEFORE UPDATE OF mtproto_client_egress_port ON inbounds BEGIN SELECT RAISE(ABORT, 'unavailable'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", "alice").UpdateColumn("outbound_tag", "pool-default").Error; err != nil {
		t.Fatal(err)
	}
	if err := (&XrayService{}).ReconcileNow(); err == nil {
		t.Fatal("binding update acknowledged a failed MTProto guard")
	}
	if _, err := os.Stat(configPath(direct.Id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old direct MTProto configuration was retained after its assigned bridge failed: %v", err)
	}
	if _, err := os.Stat(configPath(unrelated.Id)); err != nil || !mgr.HasRunning() {
		t.Fatal("an unrelated healthy MTProto worker was removed")
	}
	if err := db.Exec("DROP TRIGGER reject_reservation").Error; err != nil {
		t.Fatal(err)
	}
	desired, err := svc.ReconcileMtprotoInstances()
	if err != nil || len(desired) != 2 {
		t.Fatalf("scheduled retry did not restore the assigned route: %+v, %v", desired, err)
	}
	waitForSpawns(t, pidFile, 3)
	data, err := os.ReadFile(configPath(direct.Id))
	if err != nil || !strings.Contains(string(data), "socks5+secret://") {
		t.Fatalf("retried sidecar missing its authenticated bridge: %v", err)
	}
}

func TestMtprotoFilteredAccountEditRetainsAssignedRoute(t *testing.T) {
	setupBulkDB(t)
	vless := mkInbound(t, 37241, model.VLESS, `{"decryption":"none","clients":[]}`)
	telegram := mkInbound(t, 37242, model.MTProto, `{"clients":[]}`)
	inbounds := &InboundService{}
	clients := &ClientService{}
	if _, err := clients.Create(inbounds, &ClientCreatePayload{
		Client: model.Client{Email: "shared", Enable: true, Secret: mtprotoTestSecretA}, InboundIds: []int{vless.Id, telegram.Id},
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Model(&model.ClientRecord{}).Where("email = ?", "shared").UpdateColumn("outbound_tag", "pool").Error; err != nil {
		t.Fatal(err)
	}
	assertRoute := func(name, secret string, quota, expires int64) {
		t.Helper()
		got, err := inbounds.DesiredMtprotoInstances()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !got[0].ClientEgress || len(got[0].Secrets) != 1 || len(got[0].DirectSecrets) != 0 || len(got[0].InheritedSecrets) != 0 {
			t.Fatal("a linked MTProto identity lost its assigned exit")
		}
		s := got[0].Secrets[0]
		if s.Name != name || s.Secret != secret || s.QuotaBytes != quota || s.ExpiresUnix != expires {
			t.Fatalf("MTProto account %q retained stale identity, quota or expiry", s.Name)
		}
	}
	assertRoute("shared", mtprotoTestSecretA, 0, 0)
	if _, err := clients.UpdateByEmailJSON(inbounds, "shared", []byte(`{"email":"renamed"}`), vless.Id); err != nil {
		t.Fatal(err)
	}
	assertRoute("renamed", mtprotoTestSecretA, 0, 0)
	if _, err := clients.UpdateByEmailJSON(inbounds, "renamed", []byte(`{"secret":"`+mtprotoTestSecretB+`"}`), vless.Id); err != nil {
		t.Fatal(err)
	}
	assertRoute("renamed", mtprotoTestSecretB, 0, 0)
	if _, err := clients.UpdateByEmailJSON(inbounds, "renamed", []byte(`{"totalGB":524288,"expiryTime":4102444800000}`), vless.Id); err != nil {
		t.Fatal(err)
	}
	assertRoute("renamed", mtprotoTestSecretB, 524288, 4102444800)
	if _, err := clients.UpdateByEmailJSON(inbounds, "renamed", []byte(`{"enable":false}`), vless.Id); err != nil {
		t.Fatal(err)
	}
	if got, err := inbounds.DesiredMtprotoInstances(); err != nil || len(got) != 0 {
		t.Fatal("disabled shared identity is still served over MTProto")
	}
}

func TestMtprotoBindingReportsWorkerApplyFailureAndRetriesSameValue(t *testing.T) {
	setupConflictDB(t)
	pidFile := installFakeMtg(t)
	mgr := mtproto.GetManager()
	t.Cleanup(mgr.StopAll)
	clientSvc, inbounds := &ClientService{}, &InboundService{}
	clients := []model.Client{
		{Email: "alice", Secret: mtprotoTestSecretA, Enable: true},
		{Email: "bob", Secret: mtprotoTestSecretB, Enable: true},
	}
	seedInboundConflict(t, "mixed", "127.0.0.1", 37224, model.MTProto, "", string(mustJSON(t, map[string]any{"clients": clients})))
	ib := loadInboundByTag(t, "mixed")
	if err := clientSvc.SyncInbound(nil, ib.Id, clients); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Model(&model.ClientRecord{}).Where("email = ?", "alice").UpdateColumn("outbound_tag", "direct").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := inbounds.ReconcileMtprotoInstances(); err != nil {
		t.Fatal(err)
	}
	waitForSpawns(t, pidFile, 1)
	cfg := filepath.Join(filepath.Dir(pidFile), "mtproto", fmt.Sprintf("mtg-%d.toml", ib.Id))
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	// This fails a write even when the test runner has root privileges.
	if err := os.Mkdir(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "occupied"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	edit := func() error {
		_, err := clientSvc.UpdateByEmailJSON(inbounds, "bob", []byte(`{"outboundTag":"direct"}`))
		return err
	}
	if err := edit(); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("running MTProto config write failure did not reach the binding API: %v", err)
	}
	if mgr.HasRunning() {
		t.Fatal("client bob could still use native TCP through the stale worker")
	}
	if err := os.RemoveAll(cfg); err != nil {
		t.Fatal(err)
	}
	if err := edit(); err != nil {
		t.Fatalf("identical binding retry failed: %v", err)
	}
	waitForSpawns(t, pidFile, 2)
	data, err := os.ReadFile(cfg)
	if err != nil || strings.Contains(string(data), "[native-egress]") || !strings.Contains(string(data), "socks5+secret://") {
		t.Fatalf("retried worker still had a native account: %v", err)
	}
}
