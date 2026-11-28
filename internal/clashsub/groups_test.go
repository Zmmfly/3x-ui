package clashsub

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func groupTestNode(display, internal, provider, kind, dialer string) Node {
	proxy := map[string]any{"name": internal, "type": kind}
	if dialer != "" {
		proxy["dialer-proxy"] = dialer
	}
	return Node{Settings: Settings{Proxy: proxy, DisplayName: display, Provider: provider}}
}

func TestResolveGroupsCompilesOnlyRequiredGroupsAndKeepsDuplicateNames(t *testing.T) {
	nodes := []Node{
		groupTestNode("entry A", "a", "", "trojan", "entry group"),
		groupTestNode("entry B", "b", "", "vmess", "entry group"),
		groupTestNode("HK", "hk1", "east", "socks5", ""),
		groupTestNode("HK disabled", "off", "east", "trojan", ""),
		groupTestNode("DE", "de", "west", "http", ""),
		groupTestNode("HK", "hk2", "west", "socks5", ""),
		groupTestNode("HK temporary", "ss", "east", "ss", ""),
	}
	groups := []map[string]any{
		{"name": "entry group", "type": "select", "proxies": []any{"DIRECT", "exits"}, "default-selected": "exits"},
		{
			"name": "exits", "type": "load-balance", "use": []string{"west", "east"},
			"filter": "HK`DE", "exclude-filter": "disabled", "exclude-type": "Shadowsocks",
			"strategy": "round-robin", "url": "http://127.0.0.1/unused", "interval": 1, "icon": "local.png",
		},
		{"name": "unrelated", "type": "unknown", "proxies": []any{"missing"}},
	}
	if err := resolveDependencies(nodes, groups, 7); err != nil {
		t.Fatal(err)
	}
	native := nodes[0].Settings.Groups
	if len(native) != 2 || len(nodes[1].Settings.Groups) != 0 {
		t.Fatalf("expected two shared definitions: first %d, second %d", len(native), len(nodes[1].Settings.Groups))
	}
	child, parent := native[0], native[1]
	internalPattern := regexp.MustCompile("^xui-clash-group-[0-9a-f]{24}$")
	for _, group := range native {
		if !internalPattern.MatchString(group["name"].(string)) {
			t.Fatalf("unexpected internal name %v", group["name"])
		}
	}
	if got := child["proxies"]; !reflect.DeepEqual(got, []string{"hk2", "hk1", "de"}) {
		t.Fatalf("expanded provider members = %v", got)
	}
	if child["strategy"] != "round-robin" {
		t.Fatalf("load-balancing strategy = %v", child["strategy"])
	}
	for _, key := range []string{"use", "url", "interval", "filter", "icon"} {
		if _, ok := child[key]; ok {
			t.Fatalf("unexpected source field %q in compiled group", key)
		}
	}
	if !reflect.DeepEqual(parent["proxies"], []string{"DIRECT", child["name"].(string)}) ||
		parent["default-selected"] != child["name"] {
		t.Fatalf("rewritten parent = %#v", parent)
	}
	for _, i := range []int{0, 1} {
		if got := nodes[i].Settings.Proxy["dialer-proxy"]; got != parent["name"] {
			t.Fatalf("node %d dialer = %v", i, got)
		}
	}
}

func TestResolveGroupsIncludesAllWithinSource(t *testing.T) {
	makeNodes := func() []Node {
		return []Node{
			groupTestNode("entry", "entry", "", "trojan", "all"),
			groupTestNode("exit Z", "topZ", "", "snell", ""),
			groupTestNode("exit A", "topA", "", "trojan", ""),
			groupTestNode("exit C", "providerB", "B", "anytls", ""),
			groupTestNode("exit B", "providerA", "A", "ss", ""),
		}
	}
	groups := []map[string]any{
		{
			"name": "all", "type": "fallback", "include-all": true, "use": []any{"overridden"},
			"filter": "^exit", "proxies": []any{"REJECT"},
		},
	}
	nodes := makeNodes()
	if err := resolveDependencies(nodes, groups, 9); err != nil {
		t.Fatal(err)
	}
	group := nodes[0].Settings.Groups[0]
	if got := group["proxies"]; !reflect.DeepEqual(got, []string{"REJECT", "topA", "topZ", "providerA", "providerB"}) {
		t.Fatalf("group members = %v", got)
	}
	others := makeNodes()
	if err := resolveDependencies(others, groups, 10); err != nil {
		t.Fatal(err)
	}
	if others[0].Settings.Groups[0]["name"] == group["name"] {
		t.Fatal("same-named groups from two sources acquired the same internal name")
	}
}

func TestResolveProxyDialerUsesGlobalThenProviderScope(t *testing.T) {
	nodes := []Node{
		groupTestNode("entry 1", "entry1", "A", "trojan", "proxy"),
		groupTestNode("entry 2", "entry2", "B", "trojan", "proxy"),
		groupTestNode("proxy", "aProxy", "A", "socks5", ""),
		groupTestNode("proxy", "bProxy", "B", "socks5", ""),
	}
	if err := resolveDependencies(nodes, nil, 1); err != nil {
		t.Fatal(err)
	}
	if nodes[0].Settings.Proxy["dialer-proxy"] != "aProxy" || nodes[1].Settings.Proxy["dialer-proxy"] != "bProxy" {
		t.Fatal("same-named provider entries crossed sources")
	}
	nodes[0].Settings.Proxy["dialer-proxy"] = "proxy"
	nodes[1].Settings.Proxy["dialer-proxy"] = "proxy"
	nodes = append(nodes, groupTestNode("proxy", "rootProxy", "", "http", ""))
	if err := resolveDependencies(nodes, nil, 1); err != nil {
		t.Fatal(err)
	}
	if nodes[0].Settings.Proxy["dialer-proxy"] != "rootProxy" {
		t.Fatal("global proxy should own the native Mihomo name")
	}
}

func TestResolveGroupsRejectsDanglingAmbiguousAndCyclicReferences(t *testing.T) {
	base := []Node{
		groupTestNode("entry", "entry-native", "", "trojan", "G"),
		groupTestNode("HK", "hk1", "A", "http", ""),
		groupTestNode("HK", "hk2", "B", "http", ""),
	}
	for _, tc := range []struct {
		name   string
		groups []map[string]any
		want   string
	}{
		{"missing-group", nil, "missing"},
		{"missing-provider", []map[string]any{{"name": "G", "type": "select", "use": []any{"other"}}}, "missing"},
		{"ambiguous", []map[string]any{{"name": "G", "type": "select", "proxies": []any{"HK"}}}, "ambiguous"},
		{"node-group-cycle", []map[string]any{{"name": "G", "type": "select", "proxies": []any{"entry"}}}, "circular"},
		{"group-group-cycle", []map[string]any{
			{"name": "G", "type": "select", "proxies": []any{"cycle"}},
			{"name": "cycle", "type": "url-test", "proxies": []any{"G"}},
		}, "circular"},
		{"missing-filtered-fallback", []map[string]any{
			{"name": "G", "type": "select", "use": []any{"A"}, "filter": "unlikely", "empty-fallback": "gone"},
		}, "missing"},
		{"wrong-type", []map[string]any{{"name": "G", "type": "file", "path": "/tmp/no"}}, "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := resolveDependencies(base, tc.groups, 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unexpected error %v; wanted %q", err, tc.want)
			}
			if base[0].Settings.Proxy["dialer-proxy"] != "G" || len(base[0].Settings.Groups) != 0 {
				t.Fatalf("failed candidate modified the original")
			}
		})
	}
	chain := []Node{
		groupTestNode("outer", "1", "", "http", "inner"),
		groupTestNode("inner", "2", "", "http", "outer"),
	}
	if err := resolveDependencies(chain, nil, 1); err == nil {
		t.Fatal("node-to-node cycle accepted")
	}
}

func TestImplicitGlobalIsScopedToItsOwnSource(t *testing.T) {
	nodes := []Node{
		groupTestNode("entry", "entry-native", "P", "trojan", "GLOBAL"),
		groupTestNode("upstream", "upstream-native", "", "http", ""),
	}
	if err := resolveDependencies(nodes, nil, 4); err != nil {
		t.Fatal(err)
	}
	global := nodes[0].Settings.Groups[0]
	if !reflect.DeepEqual(global["proxies"], []string{"DIRECT", "REJECT", "upstream-native"}) {
		t.Fatalf("unexpected scope for implicit GLOBAL: %v", global)
	}
	if nodes[0].Settings.Proxy["dialer-proxy"] == "GLOBAL" || nodes[0].Settings.Proxy["dialer-proxy"] != global["name"] {
		t.Fatalf("source node was left pointing to a shared global")
	}
}

func TestResolveGroupsBoundsIncludeAllExpansion(t *testing.T) {
	const providers = 1800
	const groups = 150
	nodes := make([]Node, 0, providers+groups)
	raw := make([]map[string]any, 0, groups)
	for i := range providers {
		name := fmt.Sprintf("exit-%d", i)
		nodes = append(nodes, groupTestNode(name, "xui-clash-"+digest(name), "all", "http", ""))
	}
	for i := range groups {
		group := fmt.Sprintf("group-%d", i)
		name := fmt.Sprintf("entry-%d", i)
		nodes = append(nodes, groupTestNode(name, "xui-clash-"+digest(name), "", "http", group))
		raw = append(raw, map[string]any{"name": group, "type": "select", "use": []string{"all"}})
	}
	if err := resolveDependencies(nodes, raw, 1); err == nil || !strings.Contains(err.Error(), "expanded") {
		t.Fatalf("expected bounded materialization error, got %v", err)
	}
}
