package nodee2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	xproxy "golang.org/x/net/proxy"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const egressPoolsPath = "/panel/api/xray/outbound-pools"

func TestClashEgressPoolsRouteClientTraffic(t *testing.T) {
	bin := panelBinary(t)
	core := os.Getenv("XRAY_E2E_BINARY")
	if core == "" || os.Getenv("XUI_MIHOMO_BIN") == "" {
		t.Skip("set XRAY_E2E_BINARY and XUI_MIHOMO_BIN to exercise real Xray and Mihomo")
	}
	core, err := filepath.Abs(core)
	if err != nil {
		t.Fatal(err)
	}

	// Direct connections get a 404. Only the two loopback exits answer the trace and echo requests.
	target := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(target.Close)
	traceURL := target.URL + "/cdn-cgi/trace"
	var nlUnavailable atomic.Bool
	nl := newEgressMarkerProxy(t, target.Listener.Addr().String(), "NL", "198.51.100.7", &nlUnavailable)
	jp := newEgressMarkerProxy(t, target.Listener.Addr().String(), "JP", "203.0.113.8", nil)
	template := fmt.Sprintf(`{
		"api":{"tag":"api","services":["HandlerService","StatsService","RoutingService"]},
		"inbounds":[{"tag":"api","listen":"127.0.0.1","port":%d,"protocol":"tunnel","settings":{"rewriteAddress":"127.0.0.1"}}],
		"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"first-hop","protocol":"freedom","settings":{
			"redirect":%q,"finalRules":[{"action":"allow","ip":["127.0.0.0/8"]}]}}],
		"routing":{"rules":[{"type":"field","inboundTag":["api"],"outboundTag":"api"}]},
		"policy":{"levels":{"0":{"statsUserUplink":true,"statsUserDownlink":true}}},"stats":{}
	}`, freePort(t), nl.Listener.Addr().String())
	p := newPanel(t, bin, "egress", model.Setting{Key: "xrayTemplateConfig", Value: template},
		model.Setting{Key: "xrayOutboundTestUrl", Value: traceURL},
		model.Setting{Key: "webListen", Value: "127.0.0.1"}, model.Setting{Key: "subListen", Value: "127.0.0.1"})
	if err := os.Symlink(core, filepath.Join(p.dir, "bin", xray.GetBinaryName())); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if p.cmd != nil {
			_, _ = p.try(http.MethodPost, "/panel/api/server/stopXrayService", nil)
		}
	})
	p.start()

	// Both proxy definitions advertise JP's address. NL can only answer if the
	// panel makes the top-level Mihomo node dial its server through first-hop.
	feed := http.NewServeMux()
	feedServer := httptest.NewServer(feed)
	t.Cleanup(feedServer.Close)
	jpPort := jp.Listener.Addr().(*net.TCPAddr).Port
	feed.HandleFunc("GET /profile", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "proxies:\n  - {name: Top, type: http, server: 127.0.0.1, port: %d}\nproxy-providers:\n  local: {type: http, url: %s/provider}\n", jpPort, feedServer.URL)
	})
	feed.HandleFunc("GET /provider", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "proxies:\n  - {name: Provider, type: http, server: 127.0.0.1, port: %d}\n", jpPort)
	})
	const subscriptions = "/panel/api/xray/outbound-subs"
	sub := egressJSON[struct{ ID int }](t, egressForm(t, p, subscriptions, url.Values{
		"url": {feedServer.URL + "/profile"}, "remark": {"Local Clash"}, "tagPrefix": {"fixture"}, "allowPrivate": {"true"},
	}))
	nodes := egressJSON[[]struct {
		Tag      string
		Settings struct{ DisplayName string }
	}](t, p.call(http.MethodPost, fmt.Sprintf("%s/%d/refresh", subscriptions, sub.ID), nil))
	tags := make(map[string]string)
	for _, node := range nodes {
		tags[node.Settings.DisplayName] = node.Tag
	}
	top, provider := tags["Top"], tags["Provider"]
	if len(nodes) != 2 || top == "" || provider == "" || top == provider {
		t.Fatalf("expected two distinct top-level and provider outbounds, got %v", tags)
	}

	view := egressJSON[string](t, p.call(http.MethodPost, "/panel/api/xray/", nil))
	config := egressJSON[struct {
		XraySetting              map[string]any
		SubscriptionOutboundRefs map[string]string
	}](t, []byte(view))
	if config.SubscriptionOutboundRefs[top] == "" {
		t.Fatalf("missing durable reference for %s", top)
	}
	config.XraySetting["xuiOutboundChains"] = map[string]string{config.SubscriptionOutboundRefs[top]: "out:first-hop"}
	raw, err := json.Marshal(config.XraySetting)
	if err != nil {
		t.Fatal(err)
	}
	egressForm(t, p, "/panel/api/xray/update", url.Values{"xraySetting": {string(raw)}, "outboundTestUrl": {traceURL}})

	manual := egressJSON[egressPool](t, p.call(http.MethodPost, egressPoolsPath, map[string]any{
		"name": "Manual", "members": []string{top},
	}))
	if manual.Tag == "" || manual.ID == 0 {
		t.Fatalf("manual pool has no routing identity: %+v", manual)
	}
	p.call(http.MethodPost, egressPoolsPath+"/policy", map[string]any{
		"probeInterval": 5, "autoRegion": true, "subscriptionIds": []int{sub.ID},
	})

	var jpPool string
	eventually(t, 75*time.Second, "two scheduled per-node observations and the matching region pools", func() (bool, string) {
		state := egressJSON[egressPoolState](t, p.call(http.MethodGet, egressPoolsPath, nil))
		regions := make(map[string]string)
		for _, pool := range state.Pools {
			if pool.Tag != "" && len(pool.Members) == 1 && pool.Weights[pool.Members[0]] > 0 {
				if pool.Region == "NL" && pool.Members[0] == top || pool.Region == "JP" && pool.Members[0] == provider {
					regions[pool.Region] = pool.Tag
				}
			}
		}
		jpPool = regions["JP"]
		a, b := state.Health[top], state.Health[provider]
		return a.measured("NL", "198.51.100.7") && b.measured("JP", "203.0.113.8") && len(regions) == 2,
			fmt.Sprintf("health=%+v pools=%+v", state.Health, state.Pools)
	})

	settings := egressJSON[map[string]any](t, p.call(http.MethodPost, "/panel/api/setting/all", nil))
	settings["defaultOutboundTag"] = jpPool
	p.call(http.MethodPost, "/panel/api/setting/update", settings)
	port := freePort(t)
	p.call(http.MethodPost, "/panel/api/inbounds/add", map[string]any{
		"remark": "local egress", "listen": "127.0.0.1", "port": port, "enable": true,
		"protocol": "socks5", "settings": `{"clients":[],"udp":false}`, "streamSettings": tcpStream, "sniffing": "{}",
	})
	inbound, ok := p.inboundOnPort(port)
	if !ok {
		t.Fatal("created inbound missing from the panel")
	}
	addClient := func(name, binding string) *url.URL {
		t.Helper()
		email, password := name+"@example.test", name+"-fixture-password"
		p.call(http.MethodPost, "/panel/api/clients/add", map[string]any{
			"client":     map[string]any{"email": email, "password": password, "subId": name, "enable": true, "outboundTag": binding},
			"inboundIds": []int{inbound.Id},
		})
		return socksShareLink(t, p, name, port, email, password)
	}
	bound, unbound := addClient("egress-bound", manual.Tag), addClient("egress-unbound", "")
	waitEgressMarker(t, bound, target.URL, "NL", 1)
	waitEgressMarker(t, unbound, target.URL, "JP", 1)

	// These fresh accounts send one identical HTTP message. Compare the panel's
	// durable byte counters to the actual wire on a pooled chain and a plain node.
	for _, route := range []struct {
		name, tag, country string
	}{{"meter-pool", manual.Tag, "NL"}, {"meter-node", provider, "JP"}} {
		share := addClient(route.name, route.tag)
		up, down := egressWireBytes(t, share, target.Listener.Addr().String(), route.country)
		path := "/panel/api/clients/traffic/" + url.PathEscape(share.User.Username())
		eventually(t, 25*time.Second, route.name+" traffic charged exactly once", func() (bool, string) {
			usage := egressJSON[xray.ClientTraffic](t, p.call(http.MethodGet, path, nil))
			return usage.Up == up && usage.Down == down,
				fmt.Sprintf("panel up/down=%d/%d, wire=%d/%d", usage.Up, usage.Down, up, down)
		})
	}

	// Add JP to the manual pool, then make only NL's health request fail. NL
	// still answers ordinary messages, so failover is the panel's decision.
	p.call(http.MethodPost, fmt.Sprintf("%s/%d", egressPoolsPath, manual.ID), map[string]any{
		"name": "Manual", "members": []string{top, provider},
	})
	nlUnavailable.Store(true)
	var cycle int
	eventually(t, 45*time.Second, "failed marker probe removes NL's weight", func() (bool, string) {
		state := egressJSON[egressPoolState](t, p.call(http.MethodGet, egressPoolsPath, nil))
		for _, pool := range state.Pools {
			if pool.Tag == manual.Tag {
				cycle = pool.Weights[provider]
				return !state.Health[top].Healthy && slices.Contains(pool.Members, top) &&
					pool.Weights[top] == 0 && cycle > 0, fmt.Sprintf("pool=%+v health=%+v", pool, state.Health)
			}
		}
		return false, "manual pool missing"
	})
	// A complete round rules out a lucky selection from a stale two-member balancer.
	waitEgressMarker(t, bound, target.URL, "JP", cycle)
	p.call(http.MethodPost, "/panel/api/clients/update/egress-bound@example.test", map[string]any{"outboundTag": top})
	waitEgressMarker(t, bound, target.URL, "NL", 1)
}

type egressPool struct {
	ID      int
	Tag     string
	Region  string
	Members []string
	Weights map[string]int
}

type egressHealth struct {
	Healthy              bool
	SampleCount, DelayMs int
	Stability            float64
	Country, IPv4        string
}

func (h egressHealth) measured(country, ip string) bool {
	return h.Healthy && h.SampleCount >= 2 && h.DelayMs > 0 && h.Stability > 0 && h.Country == country && h.IPv4 == ip
}

type egressPoolState struct {
	Pools  []egressPool
	Health map[string]egressHealth
}

func egressJSON[T any](t *testing.T, b []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(b, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// The subscription and Xray settings controllers accept form-encoded fields.
func egressForm(t *testing.T, p *panel, path string, form url.Values) json.RawMessage {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, p.url()+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+p.token)
	response, err := (&http.Client{Timeout: 25 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var env envelope
	if err := json.NewDecoder(response.Body).Decode(&env); err != nil {
		t.Fatalf("POST %s: %s: %v", path, response.Status, err)
	}
	if response.StatusCode != http.StatusOK || !env.Success {
		t.Fatalf("POST %s: %s: %s", path, response.Status, env.Msg)
	}
	return env.Obj
}

// Each local HTTP CONNECT proxy serves only the fixture host. The reply includes
// the request bytes so reaching the wrong proxy or the target directly is visible.
func newEgressMarkerProxy(t *testing.T, host, country, ip string, unavailable *atomic.Bool) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != host {
			http.NotFound(w, r)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		req, err := http.ReadRequest(rw.Reader)
		if err != nil {
			return
		}
		defer req.Body.Close()
		response := httptest.NewRecorder()
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/cdn-cgi/trace":
			if unavailable != nil && unavailable.Load() {
				response.WriteHeader(http.StatusServiceUnavailable)
			} else {
				fmt.Fprintf(response, "ip=%s\nloc=%s\n", ip, country)
			}
		case req.Method == http.MethodPost && req.URL.Path == "/marker":
			fmt.Fprint(response, country+"/")
			_, _ = io.Copy(response, req.Body)
		default:
			http.NotFound(response, req)
		}
		reply := response.Result()
		defer reply.Body.Close()
		reply.ContentLength = int64(response.Body.Len())
		reply.Close = true
		_ = reply.Write(conn)
	}))
	t.Cleanup(proxy.Close)
	return proxy
}

// Only retry the SOCKS handshake. Once authenticated, exactly one request is
// written so failed application retries cannot alter the expected quota.
func egressWireBytes(t *testing.T, share *url.URL, host, country string) (up, down int64) {
	t.Helper()
	dialer, err := xproxy.FromURL(share, &net.Dialer{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var conn net.Conn
	eventually(t, 45*time.Second, share.User.Username()+" authentication", func() (bool, string) {
		conn, err = dialer.Dial("tcp", host)
		if err != nil {
			return false, err.Error()
		}
		return true, ""
	})
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	const message = "metered payload"
	request := fmt.Sprintf("POST /marker HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", host, len(message), message)
	n, err := io.WriteString(conn, request)
	if err != nil || n != len(request) {
		t.Fatalf("metered request wrote %d/%d bytes: %v", n, len(request), err)
	}
	var received bytes.Buffer
	reply, err := http.ReadResponse(bufio.NewReader(io.TeeReader(conn, &received)), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	body, err := io.ReadAll(reply.Body)
	if err != nil || reply.StatusCode != http.StatusOK || string(body) != country+"/"+message {
		t.Fatalf("metered reply: %s, body=%q, err=%v", reply.Status, body, err)
	}
	return int64(n), int64(received.Len())
}

func waitEgressMarker(t *testing.T, proxy *url.URL, target, country string, connections int) {
	t.Helper()
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	message := "hello from " + proxy.User.Username()
	consecutive := 0
	eventually(t, 45*time.Second, proxy.User.Username()+" reaching "+country, func() (bool, string) {
		response, err := client.Post(target+"/marker", "text/plain", strings.NewReader(message))
		if err != nil {
			consecutive = 0
			return false, err.Error()
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK || string(body) != country+"/"+message {
			consecutive = 0
			return false, fmt.Sprintf("%s, body=%q, err=%v", response.Status, body, err)
		}
		consecutive++
		return consecutive >= connections, fmt.Sprintf("%d/%d matching connections", consecutive, connections)
	})
}
