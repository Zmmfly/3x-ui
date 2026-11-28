package service

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto/testwire"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// MTG_E2E_BINARY is a packaged mtg-multi. The test connects to its single
// public socket as three Telegram clients; all destination DCs are loopback.
func TestMTProtoClientEgress(t *testing.T) {
	binary := os.Getenv("MTG_E2E_BINARY")
	coreBinary := os.Getenv("XRAY_E2E_BINARY")
	if binary == "" || coreBinary == "" {
		t.Skip("set MTG_E2E_BINARY and XRAY_E2E_BINARY to the packaged mtg-multi and Xray")
	}
	folder := t.TempDir()
	t.Setenv("XUI_BIN_FOLDER", folder)
	for name, path := range map[string]string{mtproto.GetBinaryName(): binary, xray.GetBinaryName(): coreBinary} {
		absolute, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(absolute, filepath.Join(folder, name)); err != nil {
			t.Fatal(err)
		}
	}

	setupBulkDB(t)
	listen := func() net.Listener {
		t.Helper()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		return listener
	}
	apiListener, publicListener := listen(), listen()
	template := isolationConfig(t)
	template.InboundConfigs[0].Port = apiListener.Addr().(*net.TCPAddr).Port
	template.Policy = []byte(`{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true}}}`)
	template.Stats = []byte(`{}`)
	template.API = []byte(`{"tag":"api","services":["HandlerService","StatsService","RoutingService"]}`)
	template.RouterConfig = []byte(`{"rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"}]}`)
	exits := []string{"east", "west", "default-exit"}
	outbounds := []any{map[string]any{"protocol": "blackhole", "tag": "blocked"}}
	for _, exit := range exits {
		outbounds = append(outbounds, map[string]any{
			"protocol": "http", "tag": exit,
			"settings": map[string]any{"servers": []any{map[string]any{
				"address": "127.0.0.1", "port": testwire.StartExit(t, exit),
			}}},
		})
	}
	template.OutboundConfigs = mustJSON(t, outbounds)
	settings := &SettingService{}
	if err := settings.saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	pools := &EgressPoolService{}
	bindings := make(map[string]string)
	var health []model.OutboundHealth
	for _, exit := range exits {
		pool, err := pools.Save(0, exit, []string{exit})
		if err != nil {
			t.Fatal(err)
		}
		bindings[exit] = pool.Tag
		health = append(health, model.OutboundHealth{Tag: exit, Healthy: true, CheckedAt: time.Now().Unix(), Stability: 1})
	}
	if err := pools.ApplyHealth(health); err != nil {
		t.Fatal(err)
	}
	if err := settings.saveSetting("defaultOutboundTag", bindings["default-exit"]); err != nil {
		t.Fatal(err)
	}
	users := []model.Client{
		{Email: "alice@mtproto", Secret: model.GenerateFakeTLSSecret("front.example"), Enable: true},
		{Email: "bob@mtproto", Secret: model.GenerateFakeTLSSecret("front.example"), Enable: true},
		{Email: "carol@mtproto", Secret: model.GenerateFakeTLSSecret("front.example"), Enable: true},
	}
	inbounds := &InboundService{}
	front := httptest.NewUnstartedServer(http.NotFoundHandler())
	front.Config.ErrorLog = log.New(io.Discard, "", 0)
	front.StartTLS()
	t.Cleanup(front.Close)
	credentialSettings := map[string]any{
		"clients": users, "routeThroughXray": false, "preferIp": "only-ipv4",
		"publicIpv4": "127.0.0.1", "domainFronting": map[string]any{"ip": "127.0.0.1", "port": front.Listener.Addr().(*net.TCPAddr).Port},
	}
	inbound, _, err := inbounds.AddInbound(&model.Inbound{
		Enable: true, Listen: "127.0.0.1", Port: publicListener.Addr().(*net.TCPAddr).Port, Tag: "mtproto-egress", Protocol: model.MTProto,
		Settings: string(mustJSON(t, credentialSettings)),
	})
	if err != nil {
		t.Fatal(err)
	}
	clients := &ClientService{}
	update := func(email string, patch map[string]any) {
		t.Helper()
		if _, err := clients.UpdateByEmailJSON(inbounds, email, mustJSON(t, patch)); err != nil {
			t.Fatal(err)
		}
	}
	update(users[0].Email, map[string]any{"outboundTag": bindings["east"]})
	update(users[1].Email, map[string]any{"outboundTag": bindings["west"]})

	readConfig := func() *xray.Config {
		t.Helper()
		cfg, err := (&XrayService{}).GetXrayConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	// Publish the real process to the panel so config regeneration retains
	// the current pool handoff listener through edits, as it does in service.
	process := xray.NewTestProcess(readConfig(), filepath.Join(folder, "config.json"))
	if err := apiListener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Stop() })
	previous, previousResult := xrayState.snapshot()
	xrayState.replace(process)
	t.Cleanup(func() {
		xrayState.replace(previous)
		xrayState.storeResult(previous, previousResult)
	})
	api := &xray.XrayAPI{}
	if err := api.Init(process.GetAPIPort()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		if _, _, err := api.GetTraffic(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("Xray statistics API on port %d: %v (%s)", process.GetAPIPort(), err, process.GetResult())
		}
	}
	manager := mtproto.GetManager()
	t.Cleanup(func() { manager.Remove(inbound.Id) })
	applySidecar := func() {
		t.Helper()
		instances, err := inbounds.DesiredMtprotoInstances()
		if err != nil || len(instances) != 1 {
			t.Fatalf("want one MTProto sidecar, got %d, %v", len(instances), err)
		}
		if !instances[0].ClientEgress || !instances[0].RouteThroughXray || instances[0].XrayRoutePort <= 0 {
			t.Fatal("the selected pools did not activate the authenticated loopback bridge")
		}
		if err := manager.Ensure(instances[0]); err != nil {
			t.Fatal(err)
		}
	}
	if err := publicListener.Close(); err != nil {
		t.Fatal(err)
	}
	applySidecar()
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(inbound.Port))
	checkRoute := func(client model.Client, want string) {
		t.Helper()
		// The manager returns when the process starts, before mtg has bound
		// the socket. Only connection refusal is a startup condition.
		var got string
		var err error
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			got, err = testwire.Request(t.Context(), addr, client.Secret)
			if !errors.Is(err, syscall.ECONNREFUSED) {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if err != nil || got != want {
			t.Fatalf("%s reached DC %q, want %q, err %v", client.Email, got, want, err)
		}
		t.Logf("%s received resPQ from the %s exit", client.Email, got)
	}
	checkRoute(users[0], "east")
	checkRoute(users[1], "west")
	checkRoute(users[2], "default-exit")
	// A user's first native sample establishes its counter baseline.
	manager.CollectTraffic()

	// The public port and every client secret remain the same through a
	// route-only edit. Use the core's normal dynamic routing update.
	update(users[0].Email, map[string]any{"outboundTag": bindings["west"]})
	update(users[1].Email, map[string]any{"outboundTag": ""})
	saveDuringTest(t, process, readConfig())
	checkRoute(users[0], "west")
	checkRoute(users[1], "default-exit")

	if err := settings.saveSetting("defaultOutboundTag", bindings["east"]); err != nil {
		t.Fatal(err)
	}
	saveDuringTest(t, process, readConfig())
	checkRoute(users[2], "east")
	checkRoute(users[0], "west")

	oldSecret := users[1].Secret
	users[1].Secret = model.GenerateFakeTLSSecret("front.example")
	update(users[1].Email, map[string]any{"secret": users[1].Secret})
	applySidecar()
	checkRoute(users[1], "east")
	checkRoute(users[0], "west")
	checkRoute(users[2], "east")
	if _, err := testwire.Request(t.Context(), addr, oldSecret); err == nil {
		t.Fatal("reloaded MTProto sidecar admitted the replaced client secret")
	}
	traffic, _ := manager.CollectTraffic()
	seen := map[string]bool{}
	for _, usage := range traffic {
		if usage.Up > 0 && usage.Down > 0 {
			seen[usage.Email] = true
		}
	}
	for _, user := range users {
		if !seen[user.Email] {
			t.Fatalf("native accounting did not attribute the exchange to %q", user.Email)
		}
	}
	_, billedAgain, err := api.GetTraffic()
	if err != nil || len(billedAgain) != 0 {
		t.Fatalf("Xray duplicated MTProto's per-client accounting: %v, %v", billedAgain, err)
	}
	update(users[2].Email, map[string]any{"totalGB": 1})
	applySidecar()
	if _, err := testwire.Request(t.Context(), addr, users[2].Secret); err == nil {
		t.Fatal("native MTProto quota accepted traffic after the allowance was exhausted")
	}
	checkRoute(users[0], "west")
}
