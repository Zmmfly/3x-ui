package clashsub

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestOverlayOptionsKeepClientRoles(t *testing.T) {
	const name = "xui-clash-0123456789abcdef01234567"
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cases := []map[string]any{
		{
			"type": "easytier", "network-name": "fixture", "network-secret": "fixture-secret",
			"peers":             []any{"tcp://192.0.2.11:11010", "udp://192.0.2.12:11010", "wss://relay.example/peer"},
			"local-private-key": key, "exit-nodes": []string{"10.44.0.1"},
			"enable-kcp-proxy": true, "enable-quic-proxy": true, "udp": true,
			"listeners": []any{}, "no-listener": true, "proxy-networks": []any{}, "latency-first": true,
		},
		{
			"type": "zerotier", "network": "0123456789abcdef", "identity-secret": "inline-fixture-identity",
			"udp": true, "orbit": []any{map[string]any{"world": "0000000000000001", "seed": "0000000001"}},
			"remote-dns-resolve": true, "dns": []string{"10.40.0.1", "https://resolver.example/dns-query"},
			"primary-port": 0, "secondary-port": -1, "tcp-fallback-mode": "auto",
		},
		{
			"type": "tailscale", "control-url": "https://control.example", "ephemeral": true,
			"exit-node": "auto:any", "auth-key": "tskey-auth-fixture", "udp": true,
			"accept-routes": true, "exit-node-allow-lan-access": true,
		},
		{"type": "tailscale", "control-url": "http://headscale.example:8080", "exit-node": "100.64.0.9"},
		{"type": "tailscale"}, // existing registration, or interactive enrollment
	}
	for _, fields := range cases {
		proxy := maps.Clone(fields)
		proxy["name"] = name
		proxy["STATE_DIR"] = "../shared"
		if proxy["type"] == "easytier" {
			proxy["Instance_Name"] = "shared"
			proxy["private-mode"] = false
			proxy["disable-kcp-input"] = false
			proxy["disable-quic-input"] = false
		}
		for range 2 { // normalizing a persisted snapshot is idempotent
			if err := NormalizeProxy(proxy); err != nil {
				t.Fatalf("normal %s outbound: %v", fields["type"], err)
			}
		}
		for field, want := range fields {
			if !reflect.DeepEqual(proxy[field], want) {
				t.Errorf("%s option %s changed", fields["type"], field)
			}
		}
		if proxy["STATE_DIR"] != nil || proxy["state-dir"] != "nodes/"+name {
			t.Errorf("%s state directory is not isolated", fields["type"])
		}
		if proxy["type"] == "easytier" && (proxy["instance-name"] != name || proxy["private-mode"] != true ||
			proxy["disable-kcp-input"] != true || proxy["disable-quic-input"] != true || proxy["enable-exit-node"] != false) {
			t.Error("EasyTier input or shared routing enabled")
		}
		clone := maps.Clone(proxy)
		cloneName := "xui-chain-adapter-" + strings.Repeat("a", 64)
		clone["name"] = cloneName
		if err := NormalizeProxy(clone); err != nil || clone["state-dir"] != "nodes/"+cloneName ||
			clone["type"] == "easytier" && clone["instance-name"] != cloneName {
			t.Errorf("cloned %s shares state: %v", clone["type"], err)
		}
	}
	other := map[string]any{"type": "future-protocol", "state-dir": "opaque", "dns": map[string]any{"header": "literal"}}
	want := maps.Clone(other)
	if err := normalizeOverlayOptions(other); err != nil || !reflect.DeepEqual(other, want) {
		t.Fatal("unrelated outbound options changed")
	}
}

func TestOverlayOptionsRejectHostAndServerRoles(t *testing.T) {
	const name = "xui-clash-aaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		kind  string
		field string
		value any
	}{
		{"easytier", "listeners", []string{"tcp://0.0.0.0:11010"}},
		{"easytier", "No_Listener", false},
		{"easytier", "mapped-listeners", []any{"udp://192.0.2.1:11010"}},
		{"easytier", "ENABLE_EXIT_NODE", 1},
		{"easytier", "proxy-networks", []string{"192.0.2.0/24"}},
		{"easytier", "peers", []any{"unix:///fixture-secret"}},
		{"easytier", "peers", []any{"ring://other-instance"}},
		{"easytier", "local-private-key", "/fixture-secret"},
		{"easytier", "local-public-key", strings.Repeat("A", 48)},
		{"zerotier", "PLANET", "fixture-secret"},
		{"zerotier", "primary-port", "12345"},
		{"zerotier", "SECONDARY_PORT", 9993},
		{"zerotier", "remote-trace-target", "0123456789"},
		{"zerotier", "remote-trace-level", 1},
		{"tailscale", "control-url", "file:///fixture-secret"},
		{"tailscale", "control-url", "/fixture-secret"},
		{"tailscale", "name", "xui-clash-../../fixture-secret"},
	} {
		p := map[string]any{"name": name, "type": tc.kind, tc.field: tc.value}
		if err := normalizeOverlayOptions(p); err == nil || strings.Contains(err.Error(), "fixture-secret") {
			t.Errorf("%s %s accepted or secret disclosed", tc.kind, tc.field)
		}
	}
	alias := map[string]any{"type": "easytier", "name": name, "no-listener": true, "No_Listener": false}
	if err := normalizeOverlayOptions(alias); err == nil {
		t.Error("ambiguous option spelling accepted")
	}
}

func TestOverlayDNSRewritesAndChecksDependencyGraph(t *testing.T) {
	for _, kind := range []string{"wireguard", "masque", "openvpn", "zerotier"} {
		client := groupTestNode("Client", "client", "sub", kind, "")
		client.Settings.Proxy["dns"] = []any{
			"TS://Tail%20網#disable-ipv6=true", "et://Local%20ET", "https://resolver.example/dns-query#h3=true", "10.0.0.1",
		}
		nodes := []Node{
			client, groupTestNode("Tail 網", "ts-local", "sub", "tailscale", ""),
			groupTestNode("Local ET", "et-local", "sub", "easytier", ""), groupTestNode("Local ET", "other", "elsewhere", "easytier", ""),
		}
		if err := resolveDependencies(nodes, nil, 3); err != nil {
			t.Fatal(err)
		}
		want := []string{"TS://ts-local#disable-ipv6=true", "et://et-local", "https://resolver.example/dns-query#h3=true", "10.0.0.1"}
		if !reflect.DeepEqual(nodes[0].Settings.Proxy["dns"], want) || nodes[0].Settings.Proxy["dialer-proxy"] != nil {
			t.Errorf("%s DNS targets or unrelated dialer changed", kind)
		}
	}
	for _, tc := range []struct {
		dns   string
		nodes []Node
		err   string
	}{
		{"ts://Missing", nil, "missing"},
		{"ts://same", []Node{groupTestNode("same", "a", "p1", "tailscale", ""), groupTestNode("same", "b", "p2", "tailscale", "")}, "ambiguous"},
		{"easytier://Wrong", []Node{groupTestNode("Wrong", "other", "", "tailscale", "")}, "must have type"},
		{"tailscale://Loop", []Node{groupTestNode("Loop", "loop", "", "tailscale", "Client")}, "circular"},
		{"TS://", nil, "named proxy"},
	} {
		client := groupTestNode("Client", "client", "", "wireguard", "")
		client.Settings.Proxy["dns"] = []string{tc.dns}
		if err := resolveDependencies(append([]Node{client}, tc.nodes...), nil, 7); err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: got %v", tc.dns, err)
		}
	}
}

func TestOverlayDNSFollowsNestedProviderRename(t *testing.T) {
	const profile = "proxies: [{name: DNS, type: tailscale}]\nproxy-providers: {inner: {type: http, url: child, override: {additional-prefix: 'Inner-'}}}"
	const child = "proxies: [{name: Client, type: zerotier, network: '0123456789abcdef', dns: ['ts://DNS']}, {name: DNS, type: tailscale}]"
	fetch := func(_ string, _ http.Header) (ProviderDocument, error) {
		return ProviderDocument{Body: []byte(child)}, nil
	}
	var priorDNS string
	for _, source := range []int{1, 2} {
		nodes, err := Parse(context.Background(), []byte(profile), "https://fixture.example/start", source, 10, fetch, nil)
		if err != nil || len(nodes) != 3 {
			t.Fatalf("nested source: %d nodes, %v", len(nodes), err)
		}
		local := nodes[2].Settings.Proxy["name"].(string)
		if nodes[2].Settings.DisplayName != "Inner-DNS" || !reflect.DeepEqual(nodes[1].Settings.Proxy["dns"], []string{"ts://" + local}) ||
			local == priorDNS || local == nodes[0].Settings.Proxy["name"] {
			t.Error("nested nameserver resolved outside its source")
		}
		priorDNS = local
	}
}
