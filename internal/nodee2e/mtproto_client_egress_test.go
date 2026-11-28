package nodee2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto/testwire"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Two real panels route the satellite's authenticated Telegram clients to
// separately marked DCs on the master, including after a cold restart.
func TestMTProtoThroughManagedPanel(t *testing.T) {
	panelBin := panelBinary(t)
	core := os.Getenv("XRAY_E2E_BINARY")
	mtg := os.Getenv("MTG_E2E_BINARY")
	if core == "" || mtg == "" {
		t.Skip("set MTG_E2E_BINARY and XRAY_E2E_BINARY alongside XUI_NODE_E2E_BINARY")
	}
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ip=192.0.2.4\nloc=JP\n")
	}))
	t.Cleanup(probe.Close)
	exit := func(tag string) map[string]any {
		return map[string]any{"tag": tag, "protocol": "http", "settings": map[string]any{
			"servers": []any{map[string]any{"address": "127.0.0.1", "port": testwire.StartExit(t, tag)}},
		}}
	}
	prepare := func(name, defaultTag string, exits ...any) *panel {
		outbounds := []any{map[string]any{"tag": "blocked", "protocol": "blackhole"}}
		raw, err := json.Marshal(map[string]any{
			"api":       map[string]any{"tag": "api", "services": []string{"HandlerService", "StatsService", "RoutingService"}},
			"inbounds":  []any{map[string]any{"tag": "api", "listen": "127.0.0.1", "port": freePort(t), "protocol": "tunnel", "settings": map[string]any{"rewriteAddress": "127.0.0.1"}}},
			"outbounds": append(outbounds, exits...),
			"routing":   map[string]any{"rules": []any{map[string]any{"type": "field", "inboundTag": []string{"api"}, "outboundTag": "api"}}},
			"stats":     map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		p := newPanel(t, panelBin, name,
			model.Setting{Key: "xrayTemplateConfig", Value: string(raw)},
			model.Setting{Key: "defaultOutboundTag", Value: defaultTag},
			model.Setting{Key: "xrayOutboundTestUrl", Value: probe.URL + "/cdn-cgi/trace"},
			model.Setting{Key: "webListen", Value: "127.0.0.1"}, model.Setting{Key: "subListen", Value: "127.0.0.1"},
			model.Setting{Key: "publicIpv4Override", Value: "192.0.2.55"}, model.Setting{Key: "publicIpv6Detect", Value: "false"},
		)
		for dest, src := range map[string]string{xray.GetBinaryName(): core, mtproto.GetBinaryName(): mtg} {
			source, err := filepath.Abs(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(source, filepath.Join(p.dir, "bin", dest)); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			if p.cmd != nil {
				_, _ = p.try(http.MethodPost, "/panel/api/server/stopXrayService", nil)
				p.stopGracefully()
			}
		})
		return p
	}
	node := prepare("mtproto-satellite", "", exit("satellite"))
	master := prepare("mtproto-master", "m-default", exit("m-default"), exit("m-east"))
	token := node.mintToken("managed", "node-sync")
	node.start()
	master.start()
	var managed struct{ Id int }
	raw := master.call(http.MethodPost, "/panel/api/nodes/add", map[string]any{
		"name": "satellite", "scheme": "http", "address": "127.0.0.1", "port": node.port,
		"basePath": "/", "apiToken": token, "enable": true, "allowPrivateAddress": true,
	})
	if err := json.Unmarshal(raw, &managed); err != nil || managed.Id == 0 {
		t.Fatalf("register satellite: id=%d, err=%v", managed.Id, err)
	}
	// MTProto requires the node to have reported its panel version.
	master.call(http.MethodPost, fmt.Sprintf("/panel/api/nodes/probe/%d", managed.Id), nil)

	port := freePort(t)
	// The satellite's legacy exit points to a distinct loopback DC, so an
	// accidental local fallback is visible without reaching Telegram.
	east := "m-east"
	pinned := model.Client{Email: ".xui-mtg-control", Secret: model.GenerateFakeTLSSecret("front.invalid"), Enable: true, OutboundTag: &east}
	other := model.Client{Email: "inherited@mtproto", Secret: model.GenerateFakeTLSSecret("front.invalid"), Enable: true}
	settings, err := json.Marshal(map[string]any{
		"clients": []model.Client{pinned, other}, "routeThroughXray": true, "routeXrayPort": freePort(t),
		"outboundTag": "satellite", "preferIp": "only-ipv4", "publicIpv4": "192.0.2.55",
	})
	if err != nil {
		t.Fatal(err)
	}
	master.call(http.MethodPost, "/panel/api/inbounds/add", map[string]any{
		"nodeId": managed.Id, "remark": "remote MTProto", "listen": "127.0.0.1", "port": port,
		"protocol": "mtproto", "enable": true, "settings": string(settings), "streamSettings": tcpStream, "sniffing": "{}",
	})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	check := func(client model.Client, want string) {
		t.Helper()
		eventually(t, 60*time.Second, client.Email+" reaches "+want, func() (bool, string) {
			got, err := testwire.Request(t.Context(), addr, client.Secret)
			return err == nil && got == want, fmt.Sprintf("marker=%q err=%v", got, err)
		})
		t.Logf("%s reached %s", client.Email, want)
	}
	check(pinned, "m-east")
	check(other, "m-default")
	master.call(http.MethodPost, "/panel/api/clients/update/"+pinned.Email, map[string]any{"outboundTag": ""})
	check(pinned, "m-default")
	master.call(http.MethodPost, "/panel/api/clients/update/"+pinned.Email, map[string]any{"outboundTag": "m-east"})
	check(pinned, "m-east")

	// Prove the node's independently reachable legacy DC is a real alternative
	// before asserting that an offline master never falls back to it.
	masterSettings := egressJSON[map[string]any](t, master.call(http.MethodPost, "/panel/api/setting/all", nil))
	masterSettings["defaultOutboundTag"] = ""
	master.call(http.MethodPost, "/panel/api/setting/update", masterSettings)
	check(other, "satellite")
	check(pinned, "m-east")
	masterSettings["defaultOutboundTag"] = "m-default"
	master.call(http.MethodPost, "/panel/api/setting/update", masterSettings)
	check(other, "m-default")

	master.call(http.MethodPost, "/panel/api/server/stopXrayService", nil)
	master.stopGracefully()
	verifyOffline := func() {
		t.Helper()
		eventually(t, 45*time.Second, "satellite authenticates the account while the master is down", func() (bool, string) {
			marker, err := testwire.Request(t.Context(), addr, pinned.Secret)
			if err == nil {
				t.Fatalf("offline master allowed %s to use exit %q", pinned.Email, marker)
			}
			return errors.Is(err, testwire.ErrNoReply), fmt.Sprint(err)
		})
	}
	verifyOffline()
	node.call(http.MethodPost, "/panel/api/server/stopXrayService", nil)
	node.stopGracefully()
	node.start()
	verifyOffline()
	master.start()
	check(pinned, "m-east")
	check(other, "m-default")
}
