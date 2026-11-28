package nodee2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func TestSOCKS5ClientLifecycle(t *testing.T) {
	bin := panelBinary(t)
	core, ok := os.LookupEnv("XRAY_E2E_BINARY")
	if !ok || core == "" {
		t.Skip("set XRAY_E2E_BINARY alongside XUI_NODE_E2E_BINARY or run make node-e2e")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		t.Fatal(err)
	}
	const privateName = "socks-proxy-only.invalid"
	// Only Xray's resolver knows this name. A client resolving it locally cannot reach the fixture.
	template := fmt.Sprintf(`{
		"api":{"tag":"api","services":["HandlerService","StatsService","RoutingService"]},
		"inbounds":[{"tag":"api","listen":"127.0.0.1","port":%d,"protocol":"tunnel","settings":{"rewriteAddress":"127.0.0.1"}}],
		"outbounds":[{"tag":"direct","protocol":"freedom","settings":{"targetStrategy":"UseIPv4"}}],
		"dns":{"hosts":{"%s":"127.0.0.1"},"servers":["localhost"]},
		"routing":{"rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"}]},
		"stats":{}
	}`, freePort(t), privateName)
	p := newPanel(t, bin, "socks5",
		model.Setting{Key: "xrayTemplateConfig", Value: template},
		model.Setting{Key: "webListen", Value: "127.0.0.1"},
		model.Setting{Key: "subListen", Value: "127.0.0.1"},
	)
	if err := os.Symlink(core, filepath.Join(p.dir, "bin", xray.GetBinaryName())); err != nil {
		t.Fatal(err)
	}
	// The harness kills its panel on cleanup. Stop the real child core before its parent.
	t.Cleanup(func() {
		if p.cmd != nil {
			_, _ = p.try(http.MethodPost, "/panel/api/server/stopXrayService", nil)
		}
	})
	p.start()
	port := freePort(t)
	p.call(http.MethodPost, "/panel/api/inbounds/add", map[string]any{
		"remark": "SOCKS accounts", "listen": "127.0.0.1", "port": port, "enable": true,
		"protocol": "socks5", "settings": `{"clients":[],"udp":false}`, "streamSettings": tcpStream, "sniffing": `{}`,
	})
	inbound, ok := p.inboundOnPort(port)
	if !ok {
		t.Fatal("created SOCKS5 inbound missing from the panel")
	}
	create := func(email, password, subID string) {
		p.call(http.MethodPost, "/panel/api/clients/add", map[string]any{
			"client":     map[string]any{"email": email, "password": password, "subId": subID, "enable": true},
			"inboundIds": []int{inbound.Id},
		})
	}
	const alice, bob = "alice+local@example.test", "bob@example.test"
	const alicePass, bobPass = "A%/?+#@pass", "B-proxy-password"
	const aliceSub, bobSub = "alice-socks-sub", "bob-socks-sub"
	create(alice, alicePass, aliceSub)
	create(bob, bobPass, bobSub)
	first := socksShareLink(t, p, aliceSub, port, alice, alicePass)
	second := socksShareLink(t, p, bobSub, port, bob, bobPass)
	second.Scheme = "socks5h"
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Host)
	}))
	defer destination.Close()
	domainURL := strings.Replace(destination.URL, "127.0.0.1", privateName, 1)
	waitSOCKSAccess(t, first, destination.URL, true)
	waitSOCKSAccess(t, second, domainURL, true)
	noAuth := *first
	noAuth.User = nil
	waitSOCKSAccess(t, &noAuth, destination.URL, false)

	const renamed, newPass = "alice-renamed@example.test", "rotated/#%+password"
	p.call(http.MethodPost, "/panel/api/clients/update/"+url.PathEscape(alice), map[string]any{"email": renamed, "password": newPass})
	updated := socksShareLink(t, p, aliceSub, port, renamed, newPass)
	waitSOCKSAccess(t, updated, destination.URL, true)
	waitSOCKSAccess(t, first, destination.URL, false)
	oldPassword := *updated
	oldPassword.User = url.UserPassword(renamed, alicePass)
	waitSOCKSAccess(t, &oldPassword, destination.URL, false)
	p.call(http.MethodPost, "/panel/api/clients/update/"+url.PathEscape(bob), map[string]any{"enable": false})
	waitSOCKSAccess(t, second, domainURL, false)
	waitSOCKSAccess(t, updated, destination.URL, true)

	p.call(http.MethodPost, "/panel/api/server/stopXrayService", nil)
	p.stop()
	p.start()
	updated = socksShareLink(t, p, aliceSub, port, renamed, newPass)
	waitSOCKSAccess(t, updated, domainURL, true)
	waitSOCKSAccess(t, second, domainURL, false)
}

func socksShareLink(t *testing.T, p *panel, subID string, port int, user, password string) *url.URL {
	t.Helper()
	var links []string
	raw := p.call(http.MethodGet, "/panel/api/clients/subLinks/"+subID, nil)
	if err := json.Unmarshal(raw, &links); err != nil {
		t.Fatal(err)
	}
	var endpoints []string
	for _, link := range links {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		endpoints = append(endpoints, u.Scheme+"://"+u.Host)
		if u.Scheme != "socks5" || u.User == nil {
			continue
		}
		local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
		if pass, ok := u.User.Password(); ok && u.User.Username() == user && pass == password && local && u.Port() == strconv.Itoa(port) {
			return u
		}
	}
	t.Fatalf("subscription %s did not return SOCKS5 port %d with the assigned credentials; endpoints: %v", subID, port, endpoints)
	return nil
}

func waitSOCKSAccess(t *testing.T, proxy *url.URL, target string, allow bool) {
	t.Helper()
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	// Account changes can wait a full 30-second restart tick before the new listener accepts connections.
	eventually(t, 45*time.Second, fmt.Sprintf("%s access from %s, allowed=%t", proxy.Scheme, proxy.User.Username(), allow), func() (bool, string) {
		resp, err := client.Get(target)
		if err != nil {
			return !allow && strings.Contains(err.Error(), "authentication"), err.Error()
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return false, err.Error()
		}
		return allow && resp.StatusCode == http.StatusOK && string(body) == resp.Request.URL.Host, fmt.Sprintf("fixture replied with status %d and body %q", resp.StatusCode, body)
	})
}
