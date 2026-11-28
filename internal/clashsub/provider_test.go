package clashsub

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/metacubex/mihomo/component/age"
)

func TestProviderOverridesKeepFilterOrderAndNumericTypes(t *testing.T) {
	input := []map[string]any{
		{"name": "East", "type": "http", "server": "a", "factor": 1.0},
		{"name": "West", "type": "http", "server": "b", "factor": 1.0},
		{"name": "West", "type": "http", "server": "c", "factor": 1.0},
	}
	filter, err := compileProxyFilters("West`.*", "", "")
	if err != nil {
		t.Fatal(err)
	}
	o, err := compileProviderOverrides(map[string]any{
		"Udp": 0, "tfo": 1, "routing-mark": "100", "up": 20,
		"override-expr": []string{".types = [(.udp | type), (.routing-mark | type), (.up | type), (.factor | type)]", ".name = \"renamed\""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compileProviderOverrides(map[string]any{"udp": "false"}); err == nil {
		t.Fatal("Mihomo boolean override accepted a quoted string")
	}
	var before, after []string
	nodes, err := o.apply(input, "", filter, func(a, b map[string]any) {
		before = append(before, a["name"].(string))
		after = append(after, b["server"].(string))
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, []string{"West", "West", "East"}) || !reflect.DeepEqual(after, []string{"b", "c", "a"}) {
		t.Fatalf("filter order or source correspondence changed: %v %v", before, after)
	}
	for _, node := range nodes {
		if node["udp"] != false || node["tfo"] != true || node["routing-mark"] != 100 || node["up"] != "20" ||
			!reflect.DeepEqual(node["types"], []any{"!!bool", "!!int", "!!str", "!!float"}) {
			t.Fatalf("unexpected fixed override types: %#v", node)
		}
	}
}

func TestProviderOverrideWorkerOutputLimits(t *testing.T) {
	nodes := []map[string]any{{"name": "one", "type": "http"}, {"name": "two", "type": "http"}}
	// A large intermediate must fail even if the next expression would remove it.
	grow := ".label = \"" + strings.Repeat("x", 72) + "\""
	for _, tc := range []struct {
		name        string
		rows        []map[string]any
		expressions []string
		limit       int
	}{
		{"intermediate", nodes[:1], []string{grow, "del(.label)"}, 80},
		{"total", nodes, []string{".udp = true"}, 65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := applyProviderInWorker(tc.rows, map[string]any{"override-expr": tc.expressions}, "", tc.limit)
			if err == nil || !strings.Contains(err.Error(), "size limit") || result != nil {
				t.Fatalf("expected atomic result-size failure, got %#v, %v", result, err)
			}
		})
	}
}

func TestProviderOverrideWorkerDeadline(t *testing.T) {
	// An incomplete request keeps the real worker waiting on its input. The
	// same parent deadline kills the process during an uninterruptible Apply.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if result, err := runProviderWorker(ctx, reader); !errors.Is(err, context.DeadlineExceeded) || result != nil {
		t.Fatalf("worker survived its deadline: %v", err)
	}
}

func TestInlineProviderAppliesNativeOverridesAfterFiltering(t *testing.T) {
	first := map[string]any{"name": "West", "type": "tuic", "server": "one.example", "port": 443}
	source := map[string]any{
		"type": "inline", "filter": "^(?!Slow).*$", "exclude-filter": "old", "exclude-type": "HTTP|ssr",
		"dialer-proxy": "old-parent",
		"override": map[string]any{
			"dialer-proxy": "new-parent", "udp": false, "additional-prefix": "[", "additional-suffix": "]",
			"proxy-name": []any{map[string]any{"pattern": "^(W)(est)$", "target": "$2-$1"}},
			"override-expr": []string{
				".name |= upcase",
				".port += 1",
				".alpn = [\"h2\", \"http/1.1\"]",
			},
		},
		"payload": []any{
			first,
			map[string]any{"name": "West", "type": "anytls", "server": "two.example", "port": 443},
			map[string]any{"name": "Slow-1", "type": "ss"},
			map[string]any{"name": "West-old", "type": "ss"},
			map[string]any{"name": "Fast", "type": "http"},
		},
	}
	nodes, err := providerNodes("test", "", source, nil, false)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %d, err = %v", len(nodes), err)
	}
	for _, p := range nodes {
		if p["name"] != "[EST-W]" || p["dialer-proxy"] != "new-parent" || p["udp"] != false || p["port"] != 444 {
			t.Fatalf("unexpected effective node: %#v", p)
		}
	}
	if first["name"] != "West" || first["port"] != 443 || nodes[0]["server"] == nodes[1]["server"] {
		t.Fatal("input mutated or same-name nodes lost")
	}
}

func TestProviderRelativeFetchAndFallback(t *testing.T) {
	const profileURL = "https://a.example/profiles/all.yaml?token=hidden"
	const remote = "proxies:\n- { name: Primary, type: socks5, server: p.example, port: 111 }"
	const expected = "https://a.example/providers/exit.yaml"
	backup := []map[string]any{{"name": "Backup", "type": "socks5", "server": "backup.example", "port": 222}}
	for _, typ := range []string{"http", "file"} {
		t.Run(typ, func(t *testing.T) {
			source := map[string]any{
				"type": typ, "url": "../providers/exit.yaml", "path": "../providers/exit.yaml", "payload": backup,
				"header": map[string]any{"User-Agent": "test", "X-Provider": []any{"one", "two"}},
			}
			calls := 0
			fetch := func(raw string, h http.Header) ([]byte, error) {
				calls++
				if raw != expected || h.Get("User-Agent") != "test" || !reflect.DeepEqual(h.Values("X-Provider"), []string{"one", "two"}) {
					t.Fatalf("unexpected provider request to %s, headers %v", raw, h)
				}
				return []byte(remote), nil
			}
			nodes, err := providerNodes("remote", profileURL, source, fetch, true)
			if err != nil || len(nodes) != 1 || nodes[0]["name"] != "Primary" || calls != 1 {
				t.Fatalf("remote nodes %v, %v; requests %d", nodes, err, calls)
			}
			failing := func(string, http.Header) ([]byte, error) { return nil, errors.New("http 503") }
			nodes, err = providerNodes("remote", profileURL, source, failing, true)
			if err != nil || len(nodes) != 1 || nodes[0]["name"] != "Backup" {
				t.Fatalf("first fetch fallback %v, %v", nodes, err)
			}
			if _, err = providerNodes("remote", profileURL, source, failing, false); err == nil || !strings.Contains(err.Error(), "503") {
				t.Fatalf("refresh with a working snapshot hid the failure: %v", err)
			}
		})
	}
}

func TestProviderURIsAndEncryptedPayload(t *testing.T) {
	const links = "socks5h://p.example:1080#Local\r\n" +
		"# provider note\r\n" +
		"anytls://secret@tls.example:443#Modern"
	secret, public, err := age.GenX25519KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	body, err := age.EncryptBytes([]byte(base64.RawURLEncoding.EncodeToString([]byte(links))), public)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := providerNodes("encrypted", "https://a.example/all",
		map[string]any{"type": "http", "url": "https://b.example/one", "age-secret-key": secret},
		func(string, http.Header) ([]byte, error) { return body, nil }, false)
	if err != nil || len(nodes) != 2 || nodes[0]["type"] != "socks5" || nodes[1]["type"] != "anytls" {
		t.Fatalf("encrypted URI provider nodes %v, err %v", nodes, err)
	}
	const broken = "socks5://good.example:444#Good\nunsupported://private-key@elsewhere\n"
	if got, err := providerContent([]byte(broken)); err == nil || len(got) != 0 || strings.Contains(err.Error(), "private-key") {
		t.Fatalf("partial or unsafe import for malformed URI document")
	}
	const ws = "vless://00000000-0000-4000-8000-000000000000@p.example:443?security=tls&type=ws&sni=s.example#ws"
	first, err := providerContent([]byte(ws))
	if err != nil {
		t.Fatal(err)
	}
	second, err := providerContent([]byte(ws))
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatal("unchanged URI provider injected random data into node identity")
	}
}

func TestProviderRejectsLocalPathsAndInvalidDeclarations(t *testing.T) {
	for _, location := range []string{"file:///etc/passwd", "/etc/resolv.conf", "C:\\private.txt", "//other-host/path"} {
		src := map[string]any{"type": "file", "path": location}
		fetch := func(string, http.Header) ([]byte, error) {
			t.Fatal("fetch called for a host file path")
			return nil, nil
		}
		if _, err := providerNodes("local", "https://p.example/sub", src, fetch, false); err == nil {
			t.Fatalf("accepted %q", location)
		}
	}
	cases := []map[string]any{
		{"type": "other"},
		{"type": "inline", "payload": []any{}},
		{"type": "http", "url": "https://example.invalid", "header": map[string]any{"Invalid Key": "private-key"}},
		{"type": "inline", "override": map[string]any{"override-expr": []string{"not-a-valid-function(\"private-key\")"}}},
		{"type": "inline", "payload": []any{map[string]any{"name": "incomplete", "password": "private-key"}}},
	}
	for _, src := range cases {
		if _, err := providerNodes("test", "https://p.example/sub", src, nil, false); err == nil || strings.Contains(err.Error(), "private-key") {
			t.Fatalf("unexpected validation error: %v", err)
		}
	}
}
