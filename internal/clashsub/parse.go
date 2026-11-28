package clashsub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type profile struct {
	Proxies   []map[string]any          `yaml:"proxies"`
	Providers map[string]map[string]any `yaml:"proxy-providers"`
	Groups    []map[string]any          `yaml:"proxy-groups"`
}

// Keep URI subscriptions on the existing parser, including long Base64 bodies.
var profileKey = regexp.MustCompile(`(?m)(^|[,{])[[:space:]]*["']?(proxies|proxy-providers|proxy-groups)["']?[[:space:]]*:`)

func IsProfile(body []byte) bool {
	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	return bytes.Contains(body, []byte("prox")) && profileKey.Match(body)
}

func decodeProfile(body []byte) (profile, error) {
	var doc profile
	dec := yaml.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&doc); err != nil {
		// Parser messages can quote a line containing a password or provider URL.
		return profile{}, errors.New("invalid Clash YAML document")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return profile{}, errors.New("expected one Clash YAML document")
	}
	return doc, nil
}

type Node struct {
	Settings Settings
	Identity string
	base     string
	alias    string
}

// Previous records the latest configuration fingerprint alongside the long-lived
// identity used by client bindings. Both survive remark collisions and reorders.
type Previous struct {
	Identity    string
	Fingerprint string
	Parameters  string
	DisplayName string
}

func digest(data ...string) string {
	h := sha256.New()
	for _, value := range data {
		fmt.Fprintf(h, "%d:", len(value))
		h.Write([]byte(value))
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// Parse collects every configured node before resolving cross-references. Any
// invalid provider or node fails the candidate as a whole, leaving the caller's
// last working snapshot available.
func Parse(ctx context.Context, body []byte, sourceURL string, sourceID, maxNodes int, fetch FetchProvider, previous []Previous) ([]Node, error) {
	doc, err := decodeProfile(body)
	if err != nil {
		return nil, err
	}
	var nodes []Node
	projected := 0
	reader := newProviderReader(sourceURL, fetch, maxNodes, len(previous) == 0)
	reader.ctx = ctx
	appendNodes := func(scope string, proxies []map[string]any) error {
		if len(proxies) > maxNodes-len(nodes) {
			return fmt.Errorf("Clash subscription exceeds the limit of %d nodes", maxNodes)
		}
		for i, proxy := range proxies {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := canonicalFields(proxy, "name", "server", "port", "dialer-proxy"); err != nil {
				return err
			}
			name, _ := proxy["name"].(string)
			kind, _ := proxy["type"].(string)
			if strings.TrimSpace(name) == "" || strings.TrimSpace(kind) == "" {
				return fmt.Errorf("Clash proxy %d in %q requires a name and type", i+1, scope)
			}
			raw, err := json.Marshal(proxy)
			if err != nil {
				return fmt.Errorf("invalid data in Clash proxy %d in %q", i+1, scope)
			}
			projected += len(raw)
			if projected > MaxDocumentBytes {
				return errors.New("expanded Clash nodes exceed the subscription size limit")
			}
			fingerprint := digest(string(raw))
			parameters := maps.Clone(proxy)
			delete(parameters, "name")
			paramsJSON, err := json.Marshal(parameters)
			if err != nil {
				return err
			}
			paramsHash := digest(string(paramsJSON))
			// A named endpoint can rotate credentials or TLS parameters. For
			// protocols without a server field use the full configuration to
			// distinguish unrelated virtual peers.
			endpoint, _ := proxy["server"].(string)
			if endpoint == "" {
				endpoint = paramsHash
			}
			origin := reader.origin(proxy)
			nodes = append(nodes, Node{
				alias:    origin.alias,
				base:     digest(origin.scope, kind, strings.ToLower(endpoint), fmt.Sprint(proxy["port"])),
				Settings: Settings{Proxy: proxy, DisplayName: name, Provider: scope, Fingerprint: fingerprint, Parameters: paramsHash},
			})
		}
		return nil
	}
	if err := appendNodes("", doc.Proxies); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Providers)) {
		proxies, err := reader.nodes(name, sourceURL, doc.Providers[name])
		if err != nil {
			return nil, fmt.Errorf("Clash provider %.128q: %w", name, err)
		}
		if err := appendNodes(name, proxies); err != nil {
			return nil, err
		}
	}
	if len(nodes) == 0 {
		return nil, errors.New("Clash subscription contains no proxy nodes")
	}
	assignIdentities(nodes, previous)
	for i := range nodes {
		node := &nodes[i]
		node.Settings.Proxy["name"] = "xui-clash-" + digest(strconv.Itoa(sourceID), node.Identity)
		if err := NormalizeProxy(node.Settings.Proxy); err != nil {
			return nil, fmt.Errorf("Clash node %.64q: %w", node.Settings.DisplayName, err)
		}
	}
	if err := resolveDependencies(nodes, append(doc.Groups, reader.groups...), sourceID); err != nil {
		return nil, err
	}
	return nodes, nil
}

// Match identical records first. For remaining records, a unique identical
// transport can be renamed, or a uniquely named endpoint can rotate credentials.
// A namesake at a different endpoint cannot inherit the former binding.
func assignIdentities(nodes []Node, previous []Previous) {
	type matchKey struct{ base, detail string }
	type candidates struct {
		old []Previous
		new []int
	}
	used := make(map[string]bool, len(nodes))
	match := func(getOld func(Previous) string, getNew func(Settings) string, identical bool) {
		groups := make(map[matchKey]*candidates)
		for _, old := range previous {
			parts := strings.Split(old.Identity, ":")
			if len(parts) < 3 || parts[0] != "clash" || used[old.Identity] {
				continue
			}
			detail := getOld(old)
			if detail == "" {
				continue
			}
			key := matchKey{parts[1], detail}
			if groups[key] == nil {
				groups[key] = &candidates{}
			}
			groups[key].old = append(groups[key].old, old)
		}
		for i, node := range nodes {
			if node.Identity != "" {
				continue
			}
			if c := groups[matchKey{node.base, getNew(node.Settings)}]; c != nil {
				c.new = append(c.new, i)
			}
		}
		for _, c := range groups {
			if !identical && (len(c.new) != 1 || len(c.old) != 1) {
				continue
			}
			for i := 0; i < min(len(c.new), len(c.old)); i++ {
				id := c.old[i].Identity
				nodes[c.new[i]].Identity, used[id] = id, true
			}
		}
	}
	match(func(p Previous) string { return p.Fingerprint }, func(s Settings) string { return s.Fingerprint }, true)
	match(func(p Previous) string { return p.Parameters }, func(s Settings) string { return s.Parameters }, false)
	match(func(p Previous) string { return p.DisplayName }, func(s Settings) string { return s.DisplayName }, false)
	for i := range nodes {
		n := &nodes[i]
		if n.Identity != "" {
			continue
		}
		prefix := "clash:" + n.base + ":" + n.Settings.Fingerprint
		id := prefix
		for suffix := 2; used[id]; suffix++ {
			id = prefix + ":" + strconv.Itoa(suffix)
		}
		n.Identity, used[id] = id, true
	}
}
