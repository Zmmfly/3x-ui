package clashsub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestClashProfileDetectionAndLimits(t *testing.T) {
	for _, body := range []string{"ss://abc", "dHJvamFuOi8vc3ludGhldGlj"} {
		if IsProfile([]byte(body)) {
			t.Fatalf("URI body detected as a profile")
		}
	}
	for _, body := range []string{"---\nproxies: []", `{"proxies":[{}]}`, "proxy-providers:\n  sample: {}"} {
		if !IsProfile([]byte(body)) {
			t.Fatalf("missed profile: %s", body)
		}
	}
	for _, body := range []string{
		"proxies: [",
		"proxies: []\nproxies: []",
		"proxies: []\n---\nproxies: []",
		"proxies: [{name: A, type: direct}, {name: B, type: direct}]",
	} {
		if _, err := Parse(context.Background(), []byte(body), "", 1, 1, nil, nil); err == nil {
			t.Fatal("invalid or over-limit document accepted")
		}
	}
}

func TestClashStableEndpointsAcrossRenameAndRotation(t *testing.T) {
	var previous []Previous
	run := func(rows ...map[string]string) []Node {
		t.Helper()
		b, err := json.Marshal(map[string]any{"proxies": rows})
		if err != nil {
			t.Fatal(err)
		}
		nodes, err := Parse(context.Background(), b, "", 7, 12, nil, previous)
		if err != nil {
			t.Fatal(err)
		}
		previous = nil
		for _, n := range nodes {
			s := n.Settings
			previous = append(previous, Previous{Identity: n.Identity, Fingerprint: s.Fingerprint, Parameters: s.Parameters, DisplayName: s.DisplayName})
		}
		return nodes
	}
	node := func(name, address, pass string) map[string]string {
		return map[string]string{"name": name, "server": address, "port": "80", "type": "http", "password": pass}
	}
	a, b := node("Same", "a.example", "one"), node("Same", "b.example", "two")
	first := run(a, b, a)
	if first[0].Identity == first[2].Identity {
		t.Fatal("duplicates share an identity")
	}
	next := run(b, a, a)
	if next[0].Identity != first[1].Identity || next[1].Identity != first[0].Identity || next[2].Identity != first[2].Identity {
		t.Fatal("reorder changed identities")
	}
	next = run(node("Renamed", "b.example", "two"), a)
	if next[0].Identity != first[1].Identity {
		t.Fatal("renaming lost a binding")
	}
	next = run(node("Renamed", "b.example", "new"), node("Same", "c.example", "one"))
	if next[0].Identity != first[1].Identity || next[1].Identity == first[0].Identity {
		t.Fatal("rotation or endpoint replacement lost identity separation")
	}
	next = run(node("Different", "b.example", "different"))
	if next[0].Identity == first[1].Identity {
		t.Fatal("different label and credentials took over an old endpoint")
	}
}

func TestNestedProviderRedirectScopesGroupsAndCycles(t *testing.T) {
	const root = "https://fixture.example/root.yaml"
	docs := map[string]ProviderDocument{
		"https://fixture.example/nested": {URL: "https://fixture.example/path/inner.yaml", Body: []byte(`proxies:
  - {name: Edge, type: socks5, server: edge.example, port: 9090, dialer-proxy: Region}
proxy-providers:
  second: {type: file, path: child.yaml}
proxy-groups:
  - {name: Region, type: select, use: [second], default-selected: Another}
`)},
		"https://fixture.example/path/child.yaml": {Body: []byte(`proxies:
  - {name: Another, type: http, server: relay.example, port: 3128}
`)},
	}
	fetch := func(target string, _ http.Header) (ProviderDocument, error) {
		d, ok := docs[target]
		if !ok {
			t.Fatalf("unexpected URL %s", target)
		}
		return d, nil
	}
	first := []byte(`proxy-providers:
  outer: {type: http, url: nested, override: {additional-prefix: "P-"}}
`)
	nodes, err := Parse(context.Background(), first, root, 8, 20, fetch, nil)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nested result %d: %v", len(nodes), err)
	}
	edge, relay := nodes[0].Settings, nodes[1].Settings
	if edge.DisplayName != "P-Edge" || relay.DisplayName != "P-Another" || len(edge.Groups) != 1 || edge.Groups[0]["name"] != edge.Proxy["dialer-proxy"] || edge.Groups[0]["default-selected"] != relay.Proxy["name"] {
		t.Fatalf("nested group did not follow transformed nodes: %+v", edge.Groups)
	}
	member := edge.Groups[0]["proxies"].([]string)
	if len(member) != 1 || member[0] != relay.Proxy["name"] {
		t.Fatalf("nested group member %v", member)
	}
	docs["https://fixture.example/path/child.yaml"] = ProviderDocument{Body: []byte(`proxy-providers: {cycle: {type: http, url: ./inner.yaml}}`)}
	if _, err = Parse(context.Background(), first, root, 8, 20, fetch, nil); err == nil || !strings.Contains(err.Error(), "circular") {
		t.Fatalf("cycle accepted: %v", err)
	}
}
