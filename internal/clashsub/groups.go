package clashsub

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/metacubex/mihomo/common/structure"
)

// All names in a remote document are resolved inside that document before the
// panel combines several subscriptions into a single Mihomo instance.
type dependency struct {
	name, internal, kind string
	provider             string
	node                 *Node
	group                map[string]any

	state   uint8
	targets []*dependency
	config  map[string]any
	stored  []map[string]any
}

type dependencyGraph struct {
	globals     map[string][]*dependency
	byName      map[string][]*dependency
	providers   map[string][]*dependency
	memberBytes int
}

func resolveDependencies(nodes []Node, rawGroups []map[string]any, sourceID int) error {
	if !slices.ContainsFunc(nodes, func(node Node) bool {
		value := node.Settings.Proxy["dialer-proxy"]
		return value != nil && value != "" || node.Settings.Proxy["dns"] != nil
	}) {
		return nil
	}
	g := dependencyGraph{
		globals:   make(map[string][]*dependency),
		byName:    make(map[string][]*dependency),
		providers: make(map[string][]*dependency),
	}
	for _, name := range []string{"DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS", "PASS-RULE"} {
		g.globals[name] = []*dependency{{name: name, internal: name, kind: name}}
	}
	roots := make([]*dependency, 0, len(nodes))
	for i := range nodes {
		cfg := &nodes[i].Settings
		internal, _ := cfg.Proxy["name"].(string)
		kind, _ := cfg.Proxy["type"].(string)
		d := &dependency{name: cfg.DisplayName, internal: internal, kind: kind, provider: cfg.Provider, node: &nodes[i]}
		g.byName[d.name] = append(g.byName[d.name], d)
		if nodes[i].alias != "" {
			g.globals[nodes[i].alias] = append(g.globals[nodes[i].alias], d)
		}
		g.providers[d.provider] = append(g.providers[d.provider], d)
		if d.provider == "" {
			g.globals[d.name] = append(g.globals[d.name], d)
		}
		roots = append(roots, d)
	}
	addGroup := func(group map[string]any) {
		name, _ := group["name"].(string)
		if name == "" {
			return // unrelated policy groups are outside the imported outbounds
		}
		internal := "xui-clash-group-" + digest(strconv.Itoa(sourceID), name)
		kind, _ := group["type"].(string)
		d := &dependency{name: name, internal: internal, kind: kind, group: group}
		g.globals[name] = append(g.globals[name], d)
	}
	for _, group := range rawGroups {
		addGroup(group)
	}
	// The native implicit GLOBAL is a selector over this document's roots
	// and named policies. A source must never reach the sidecar-wide GLOBAL.
	if len(g.globals["GLOBAL"]) == 0 {
		names := []string{"DIRECT", "REJECT"}
		for _, root := range g.providers[""] {
			names = append(names, root.name)
		}
		for _, group := range rawGroups {
			if n, _ := group["name"].(string); n != "" {
				names = append(names, n)
			}
		}
		addGroup(map[string]any{"name": "GLOBAL", "type": "select", "proxies": names})
	}
	for _, root := range roots {
		if err := g.visit(root, root); err != nil {
			return err
		}
	}
	for _, root := range roots {
		// The service updates a whole source atomically, and the sidecar
		// compiles all of its nodes together. Store each group once even
		// when thousands of nodes share the same dialer.
		root.node.Settings.Groups = root.stored
		if dialer := root.node.Settings.Proxy["dialer-proxy"]; dialer != nil && dialer != "" {
			root.node.Settings.Proxy["dialer-proxy"] = root.targets[0].internal
		}
	}
	return nil
}

func (g *dependencyGraph) lookup(name, provider string) (*dependency, error) {
	// Native Mihomo named dialers first refer to the top-level proxies and
	// groups. For flattened providers, prefer the entry's own source.
	matches := g.globals[name]
	if len(matches) == 0 {
		for _, d := range g.byName[name] {
			if provider != "" && d.provider == provider {
				matches = append(matches, d)
			}
		}
		if len(matches) == 0 {
			matches = g.byName[name]
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("missing proxy or group %.128q", name)
	case 1:
		return matches[0], nil
	default:
		return nil, fmt.Errorf("ambiguous proxy or group %.128q", name)
	}
}

func (g *dependencyGraph) resolveOverlayDNS(d *dependency, nested bool) error {
	return RewriteOverlayDNS(d.node.Settings.Proxy, func(kind, name string) (string, error) {
		if nested && len(g.globals[name]) == 0 && len(g.byName[name]) == 0 {
			// A child can reference a proxy supplied by its enclosing profile.
			return name, nil
		}
		target, err := g.lookup(name, d.provider)
		if err != nil {
			return "", err
		}
		if target.node == nil || target.kind != kind {
			return "", fmt.Errorf("proxy %.128q must have type %s", name, kind)
		}
		d.targets = append(d.targets, target)
		return target.internal, nil
	})
}

func (g *dependencyGraph) visit(d, owner *dependency) error {
	switch d.state {
	case 1:
		return fmt.Errorf("circular Clash dialer dependency at %.128q", d.name)
	case 2:
		return nil
	}
	d.state = 1
	if d.group != nil {
		if err := g.expandGroup(d); err != nil {
			return fmt.Errorf("Clash group %.128q: %w", d.name, err)
		}
	} else if d.node != nil {
		if raw := d.node.Settings.Proxy["dialer-proxy"]; raw != nil && raw != "" {
			ref, ok := raw.(string)
			if !ok {
				return fmt.Errorf("Clash node %.128q: dialer-proxy must be a name", d.name)
			}
			target, err := g.lookup(ref, d.provider)
			if err != nil {
				return fmt.Errorf("Clash node %.128q: %w", d.name, err)
			}
			d.targets = []*dependency{target}
		}
		if err := g.resolveOverlayDNS(d, false); err != nil {
			return fmt.Errorf("Clash node %.128q: %w", d.name, err)
		}
	}
	for _, child := range d.targets {
		if err := g.visit(child, owner); err != nil {
			return err
		}
	}
	if d.config != nil {
		owner.stored = append(owner.stored, d.config)
	}
	d.state = 2
	return nil
}

// The weakly typed decoder also accepts the scalar forms supported by the
// upstream parser. Other fields in a remote group are never activated here.
type dependencyGroupOptions struct {
	Proxies             []string `group:"proxies,omitempty"`
	Use                 []string `group:"use,omitempty"`
	IncludeAll          bool     `group:"include-all,omitempty"`
	IncludeAllProxies   bool     `group:"include-all-proxies,omitempty"`
	IncludeAllProviders bool     `group:"include-all-providers,omitempty"`
	Filter              string   `group:"filter,omitempty"`
	ExcludeFilter       string   `group:"exclude-filter,omitempty"`
	ExcludeType         string   `group:"exclude-type,omitempty"`
	DefaultSelected     string   `group:"default-selected,omitempty"`
	EmptyFallback       string   `group:"empty-fallback,omitempty"`
}

// Group exclude-type uses adapter names (for example Shadowsocks), while
// provider exclude-type uses the input YAML type (ss).
func groupAdapterType(kind string) string {
	switch kind {
	case "ss":
		return "Shadowsocks"
	case "ssr":
		return "ShadowsocksR"
	case "select":
		return "Selector"
	default:
		return strings.ReplaceAll(kind, "-", "")
	}
}

func groupMatches(items []*dependency, accepts []*proxyFilter, keepUnmatched bool) ([]*dependency, error) {
	if len(accepts) == 0 {
		return items, nil
	}
	var out []*dependency
	seen := make(map[*dependency]bool)
	for _, allow := range accepts {
		for _, item := range items {
			if seen[item] {
				continue
			}
			match, err := allow.match(item.name, groupAdapterType(item.kind))
			if err != nil {
				return nil, err
			}
			if match {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	if keepUnmatched {
		for _, item := range items {
			if !seen[item] {
				out = append(out, item)
			}
		}
	}
	return out, nil
}

func (g *dependencyGraph) groupCandidates(options dependencyGroupOptions) ([]*dependency, error) {
	use := options.Use
	if options.IncludeAll || options.IncludeAllProviders {
		use = slices.DeleteFunc(slices.Sorted(maps.Keys(g.providers)), func(p string) bool { return p == "" })
	}
	if len(options.Proxies) == 0 && len(use) == 0 && !options.IncludeAll && !options.IncludeAllProxies {
		return nil, fmt.Errorf("missing proxies or use")
	}
	var items []*dependency
	for _, name := range options.Proxies {
		ref, err := g.lookup(name, "")
		if err != nil {
			return nil, err
		}
		items = append(items, ref)
	}
	var accepts []*proxyFilter
	if options.Filter != "" {
		for _, pattern := range strings.Split(options.Filter, "`") {
			allow, err := compileProxyFilters(pattern, "", "")
			if err != nil {
				return nil, err
			}
			accepts = append(accepts, allow)
		}
	}
	restrictions, err := compileProxyFilters("", options.ExcludeFilter, options.ExcludeType)
	if err != nil {
		return nil, err
	}
	if options.IncludeAll || options.IncludeAllProxies {
		roots := slices.Clone(g.providers[""])
		slices.SortStableFunc(roots, func(a, b *dependency) int { return strings.Compare(a.name, b.name) })
		selected, err := groupMatches(roots, accepts, false)
		if err != nil {
			return nil, err
		}
		items = append(items, selected...)
	}
	staticMembers := len(items)
	usedProviders := make(map[string]bool, len(use))
	for _, provider := range use {
		if usedProviders[provider] {
			continue
		}
		usedProviders[provider] = true
		nodes, exists := g.providers[provider]
		if !exists || provider == "" {
			return nil, fmt.Errorf("missing provider %.128q", provider)
		}
		selected, err := groupMatches(nodes, accepts, false)
		if err != nil {
			return nil, err
		}
		items = append(items, selected...)
	}
	if len(accepts) > 1 && (len(use) > 1 || (len(use) == 1 && staticMembers > 0)) {
		// Mihomo prioritizes filter alternatives across multiple providers.
		items, err = groupMatches(items, accepts, true)
		if err != nil {
			return nil, err
		}
	}
	var kept []*dependency
	seen := make(map[*dependency]bool)
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		ok, err := restrictions.match(item.name, groupAdapterType(item.kind))
		if err != nil {
			return nil, err
		}
		if ok {
			kept = append(kept, item)
		}
	}
	return kept, nil
}

func (g *dependencyGraph) expandGroup(d *dependency) error {
	raw := d.group
	switch d.kind {
	case "select", "fallback", "url-test", "load-balance":
	default:
		return fmt.Errorf("unsupported Mihomo group type %.128q", d.kind)
	}
	var options dependencyGroupOptions
	decoder := structure.NewDecoder(structure.Option{TagName: "group", WeaklyTypedInput: true})
	if err := decoder.Decode(raw, &options); err != nil {
		return fmt.Errorf("invalid group options")
	}
	items, err := g.groupCandidates(options)
	if err != nil {
		return err
	}
	members := make([]string, 0, len(items))
	selectedInternal := ""
	for _, item := range items {
		members = append(members, item.internal)
		d.targets = append(d.targets, item)
		if item.name == options.DefaultSelected || (item.node != nil && item.node.alias != "" && item.node.alias == options.DefaultSelected) {
			if selectedInternal != "" {
				return fmt.Errorf("ambiguous default-selected %.128q", options.DefaultSelected)
			}
			selectedInternal = item.internal
		}
	}
	config := map[string]any{"name": d.internal, "type": d.kind}
	// This is a server-side bootstrap group. Accept only native selection
	// options; the core supplies its ordinary probe URL and the panel owns
	// scheduled probes. Remote UI, listeners and arbitrary health URLs have
	// no role in resolving a dependency.
	for _, key := range []string{"strategy", "hash-key", "disable-udp", "tolerance"} {
		if value, ok := raw[key]; ok {
			config[key] = value
		}
	}
	fallback := g.globals["COMPATIBLE"][0]
	if name := options.EmptyFallback; name != "" {
		fallback, err = g.lookup(name, "")
		if err != nil {
			return err
		}
		if fallback.group != nil {
			return fmt.Errorf("empty-fallback %.128q must be a proxy", name)
		}
		config["empty-fallback"] = fallback.internal
	}
	if len(members) == 0 {
		members = append(members, fallback.internal)
	}
	if !slices.Contains(d.targets, fallback) {
		d.targets = append(d.targets, fallback)
	}
	if selectedInternal != "" {
		config["default-selected"] = selectedInternal
	}
	// A short include-all field can otherwise expand into the entire node
	// inventory repeatedly across many different referenced groups.
	for _, member := range members {
		g.memberBytes += len(member) + 3 // quoted member and separator
		if g.memberBytes > MaxDocumentBytes {
			return fmt.Errorf("expanded Clash group members exceed %d bytes", MaxDocumentBytes)
		}
	}
	config["proxies"] = members
	d.config = config
	return nil
}
