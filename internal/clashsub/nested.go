package clashsub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"

	"github.com/metacubex/mihomo/component/age"
)

// URL is the final URL after redirects. Relative file and HTTP providers use
// this location even when a child manifest itself redirected to another path.
type ProviderDocument struct {
	URL  string
	Body []byte
}

type FetchProvider func(string, http.Header) (ProviderDocument, error)

type providerReader struct {
	fetch         FetchProvider
	ctx           context.Context
	groupBytes    int
	active        map[string]bool
	path          []string
	origins       map[uintptr]providerOrigin
	groups        []map[string]any
	maxNodes      int
	requests      int
	allowFallback bool
}

func newProviderReader(sourceURL string, fetch FetchProvider, maxNodes int, fallback bool) *providerReader {
	return &providerReader{fetch: fetch, ctx: context.Background(), origins: make(map[uintptr]providerOrigin), active: map[string]bool{sourceURL: true}, maxNodes: maxNodes, allowFallback: fallback}
}

func (r *providerReader) load(location *url.URL, p Provider) ([]map[string]any, error) {
	if r.fetch == nil {
		return nil, errors.New("provider transport is unavailable")
	}
	location.Fragment = ""
	target := location.String()
	if r.active[target] {
		return nil, errors.New("circular provider reference")
	}
	if len(r.active) >= 64 || r.requests >= r.maxNodes {
		return nil, errors.New("provider nesting or request limit exceeded")
	}
	r.requests++
	doc, err := r.fetch(target, p.Header)
	if err != nil {
		return nil, err // the subscription transport redacts URL credentials
	}
	finalURL := target
	if doc.URL != "" {
		finalURL = doc.URL
	}
	if r.active[finalURL] {
		return nil, errors.New("circular provider redirect")
	}
	r.active[target], r.active[finalURL] = true, true
	defer delete(r.active, target)
	defer delete(r.active, finalURL)
	if p.SizeLimit > 0 && int64(len(doc.Body)) > p.SizeLimit {
		return nil, errors.New("provider document exceeds its size-limit")
	}
	body, err := age.DecryptBytes(doc.Body, p.AgeSecretKey)
	if err != nil {
		return nil, errors.New("could not decrypt the provider document")
	}
	if !IsProfile(body) {
		return providerContent(body)
	}
	profile, err := decodeProfile(body)
	if err != nil {
		return nil, err
	}
	if profile.Proxies == nil && len(profile.Providers) == 0 {
		return nil, errors.New("provider document needs proxies or proxy-providers")
	}
	rows := profile.Proxies
	children := make(map[string][]map[string]any, len(profile.Providers))
	for _, child := range slices.Sorted(maps.Keys(profile.Providers)) {
		nodes, err := r.nodes(child, finalURL, profile.Providers[child])
		if err != nil {
			return nil, err
		}
		if len(nodes) > r.maxNodes-len(rows) {
			return nil, fmt.Errorf("provider exceeds the limit of %d nodes", r.maxNodes)
		}
		children[child] = nodes
		rows = append(rows, nodes...)
	}
	r.mark(profile.Proxies)
	if err := r.nestedGroups(profile, children); err != nil {
		return nil, err
	}
	return rows, nil
}

type providerOrigin struct {
	// Retain the original map during this parse. Each transformed node inherits
	// this information outside its user-editable mapping.
	node         map[string]any
	scope, alias string
}

func (r *providerReader) mark(rows []map[string]any) {
	duplicates := make(map[string]int)
	scope := digest(r.path...)
	for _, row := range rows {
		if row == nil {
			continue
		}
		ptr := reflect.ValueOf(row).Pointer()
		if _, found := r.origins[ptr]; found {
			continue
		}
		key := digest(scope, fmt.Sprint(row["name"]), fmt.Sprint(row["type"]), fmt.Sprint(row["server"]), fmt.Sprint(row["port"]))
		duplicates[key]++
		alias := "xui-clash-ref-" + key + "-" + strconv.Itoa(duplicates[key])
		r.origins[ptr] = providerOrigin{row, scope, alias}
	}
}

func (r *providerReader) inherit(from, to map[string]any) {
	before := reflect.ValueOf(from).Pointer()
	origin := r.origins[before]
	delete(r.origins, before)
	origin.node = to
	r.origins[reflect.ValueOf(to).Pointer()] = origin
}

func (r *providerReader) origin(proxy map[string]any) providerOrigin {
	return r.origins[reflect.ValueOf(proxy).Pointer()]
}

// A provider can serve a full profile. Resolve its own groups and provider
// memberships before an enclosing provider filters or renames the nodes.
func (r *providerReader) nestedGroups(doc profile, children map[string][]map[string]any) error {
	g := dependencyGraph{globals: map[string][]*dependency{}, byName: map[string][]*dependency{}, providers: map[string][]*dependency{}}
	for _, name := range []string{"DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS", "PASS-RULE"} {
		g.globals[name] = []*dependency{{name: name, internal: name, kind: name}}
	}
	var nodes []*dependency
	addRows := func(rows []map[string]any, provider string) {
		for _, proxy := range rows {
			if proxy == nil {
				continue
			}
			name, _ := proxy["name"].(string)
			kind, _ := proxy["type"].(string)
			d := &dependency{name: name, internal: r.origin(proxy).alias, kind: kind, provider: provider, node: &Node{Settings: Settings{Proxy: proxy}}}
			nodes = append(nodes, d)
			g.byName[name] = append(g.byName[name], d)
			g.providers[provider] = append(g.providers[provider], d)
			if provider == "" {
				g.globals[name] = append(g.globals[name], d)
			}
		}
	}
	addRows(doc.Proxies, "")
	for _, name := range slices.Sorted(maps.Keys(children)) {
		addRows(children[name], name)
	}
	scope := digest(r.path...)
	if !slices.ContainsFunc(doc.Groups, func(group map[string]any) bool { return group["name"] == "GLOBAL" }) {
		members := []string{"DIRECT", "REJECT"}
		for _, item := range g.providers[""] {
			members = append(members, item.name)
		}
		for _, group := range doc.Groups {
			if n, ok := group["name"].(string); ok && n != "" {
				members = append(members, n)
			}
		}
		doc.Groups = append(doc.Groups, map[string]any{"name": "GLOBAL", "type": "select", "proxies": members})
	}
	for _, group := range doc.Groups {
		name, _ := group["name"].(string)
		kind, _ := group["type"].(string)
		if name != "" {
			d := &dependency{name: name, internal: "xui-clash-policy-" + digest(scope, name), kind: kind, group: group}
			g.globals[name] = append(g.globals[name], d)
		}
	}
	var includeGroup func(*dependency) error
	includeGroup = func(d *dependency) error {
		if d.group == nil || d.state == 2 {
			return nil
		}
		if d.state == 1 {
			return fmt.Errorf("circular nested Clash group %.128q", d.name)
		}
		d.state = 1
		if err := g.expandGroup(d); err != nil {
			return err
		}
		for _, target := range d.targets {
			if err := includeGroup(target); err != nil {
				return err
			}
		}
		r.groups = append(r.groups, d.config)
		d.state = 2
		return nil
	}
	for _, d := range nodes {
		proxy := d.node.Settings.Proxy
		if err := canonicalFields(proxy, "dialer-proxy"); err != nil {
			return err
		}
		if err := g.resolveOverlayDNS(d, true); err != nil {
			return err
		}
		ref, _ := proxy["dialer-proxy"].(string)
		if ref == "" || (len(g.globals[ref]) == 0 && len(g.byName[ref]) == 0) {
			continue
		}
		target, err := g.lookup(ref, d.provider)
		if err != nil {
			return err
		}
		if err := includeGroup(target); err != nil {
			return err
		}
		proxy["dialer-proxy"] = target.internal
	}
	r.groupBytes += g.memberBytes
	if r.groupBytes > MaxDocumentBytes {
		return errors.New("expanded nested groups exceed the subscription size limit")
	}
	return nil
}
