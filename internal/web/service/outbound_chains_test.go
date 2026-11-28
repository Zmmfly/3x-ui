package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestXraySettingsRejectsManagedOutboundChainCycle(t *testing.T) {
	setupSettingTestDB(t)
	template := `{"outbounds":[{"tag":"first","protocol":"freedom"},{"tag":"second","protocol":"freedom","streamSettings":{"sockopt":{"dialerProxy":"first"}}}],"xuiOutboundChains":{"out:first":"out:second"}}`
	err := (&XraySettingService{}).CheckXrayConfig(template)
	if err == nil || !strings.Contains(err.Error(), "outbound chain cycle") {
		t.Fatalf("cycle closes through a native dialerProxy, got %v", err)
	}
}

func TestSubscriptionChainTraversesPrecedingOutboundAfterRefresh(t *testing.T) {
	setupSettingTestDB(t)
	clientPort, receiverPort := freeLoopbackPort(t), freeLoopbackPort(t)
	closedPort := freeLoopbackPort(t)
	const secret = "loopback-test-password"
	link := fmt.Sprintf("trojan://%s@127.0.0.1:%d?security=none#exit", secret, closedPort)
	subID := serveOutboundSubscription(t, "fixture", func(_ int) string { return link })
	refreshOutboundTags(t, subID)
	subs := &OutboundSubscriptionService{}
	_, refs, err := subs.ActiveOutboundCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ref := refs["fixture-exit"]
	if !strings.HasPrefix(ref, fmt.Sprintf("sub:%d:", subID)) {
		t.Fatalf("missing stable node ref: %v", refs)
	}
	sub, err := subs.Get(subID)
	if err != nil {
		t.Fatal(err)
	}
	if err := subs.Update(subID, "", sub.Url, "renamed", "", true, 600, true, false, false); err != nil {
		t.Fatal(err)
	}
	refreshOutboundTags(t, subID)
	apiPort := freeLoopbackPort(t)
	allowLoopback := []any{map[string]any{"action": "allow", "ip": []string{"127.0.0.0/8"}}}
	template := map[string]any{
		"xuiOutboundChains": map[string]string{ref: "out:hop", "out:dependent": ref},
		"api":               map[string]any{"tag": "api", "services": []string{"HandlerService"}},
		"inbounds": []any{
			map[string]any{"tag": "api", "protocol": "tunnel", "listen": "127.0.0.1", "port": apiPort, "settings": map[string]any{"address": "127.0.0.1"}},
			map[string]any{"tag": "client", "protocol": "socks", "listen": "127.0.0.1", "port": clientPort, "settings": map[string]any{"auth": "noauth"}},
			map[string]any{"tag": "exit", "protocol": "trojan", "listen": "127.0.0.1", "port": receiverPort, "settings": map[string]any{"clients": []any{map[string]any{"password": secret}}}},
		},
		"outbounds": []any{
			map[string]any{"tag": "direct", "protocol": "freedom", "settings": map[string]any{"finalRules": allowLoopback}},
			map[string]any{"tag": "hop", "protocol": "freedom", "settings": map[string]any{"finalRules": allowLoopback, "redirect": fmt.Sprintf("127.0.0.1:%d", receiverPort)}},
			map[string]any{"tag": "dependent", "protocol": "freedom"},
		},
		"routing": map[string]any{"rules": []any{
			map[string]any{"type": "field", "inboundTag": []string{"client"}, "outboundTag": "renamed-exit"},
			map[string]any{"type": "field", "inboundTag": []string{"exit"}, "outboundTag": "direct"},
		}},
	}
	if err := (&XraySettingService{}).SaveXraySetting(string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	startIsolationInstance(t, cfg)
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "arrived-via-hop") }))
	t.Cleanup(dst.Close)
	proxyURL, _ := url.Parse(fmt.Sprintf("socks5h://127.0.0.1:%d", clientPort))
	tr := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	res, err := client.Get(dst.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(body) != "arrived-via-hop" {
		t.Fatalf("body %q, err %v", body, err)
	}

	// A replacement can inherit the old printable tag. A dependent must not dial it or become direct.
	link = strings.Replace(link, secret, "another-node-credential", 1)
	refreshOutboundTags(t, subID)
	cfg, err = (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := decodeChainNodes(cfg.OutboundConfigs)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if node["tag"] == "dependent" {
			if node["protocol"] != "blackhole" {
				t.Fatalf("missing upstream didn't block dependent: %v", node)
			}
			return
		}
	}
	t.Fatal("dependent outbound missing")
}

func TestNativeGroupAndPoolLoopIsRejectedOrPruned(t *testing.T) {
	setupSettingTestDB(t)
	tx := database.GetDB()
	snapshot := `[ {"tag":"native","protocol":"mihomo","settings":{"proxy":{"name":"source-native","dialer-proxy":"source-group"},"groups":[{"name":"source-group","proxies":["source-parent"]}]}},{"tag":"parent","protocol":"mihomo","settings":{"proxy":{"name":"source-parent"}}}]`
	sub := model.OutboundSubscription{Enabled: true, LastFetchedOutbounds: snapshot, LinkIdentities: `{"native-id":"native","parent-id":"parent"}`}
	if err := tx.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	template := map[string]any{"outbounds": []any{}, "xuiOutboundChains": map[string]string{subscriptionChainRef(sub.Id, "parent-id"): "out:xui-pool-2"}}
	if err := (&SettingService{}).saveSetting("xrayTemplateConfig", string(mustJSON(t, template))); err != nil {
		t.Fatal(err)
	}
	members := map[string][]string{"xui-pool-2": {"native", "parent", "healthy"}}
	if err := ValidateOutboundPoolChainMembers(tx, members); err == nil || !strings.Contains(err.Error(), "outbound chain cycle") {
		t.Fatalf("manual pool admitted an indirect native-group loop: %v", err)
	}
	if err := PruneRegionalPoolCycles(tx, members, map[string]bool{"xui-pool-2": true}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(members["xui-pool-2"], []string{"healthy"}) {
		t.Fatalf("after pruning: %v", members)
	}
	if err := ValidateOutboundPoolChainMembers(tx, members); err != nil {
		t.Fatal(err)
	}
}
