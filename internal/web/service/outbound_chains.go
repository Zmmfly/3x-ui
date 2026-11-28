package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
)

type outboundChainTemplate struct {
	Chains map[string]string `json:"xuiOutboundChains"`
}

func subscriptionChainRef(id int, identity string) string {
	return fmt.Sprintf("sub:%d:%x", id, sha256.Sum256([]byte(identity)))
}

func subscriptionNodeRefs(sub *model.OutboundSubscription, items []any) []string {
	var identities map[string]string
	_ = json.Unmarshal([]byte(sub.LinkIdentities), &identities)
	byTag := make(map[string]string, len(identities))
	for identity, tag := range identities {
		byTag[tag] = subscriptionChainRef(sub.Id, identity)
	}
	refs := make([]string, len(items))
	for i, item := range items {
		node, _ := item.(map[string]any)
		tag, _ := node["tag"].(string)
		refs[i] = byTag[tag]
		if tag != "" && refs[i] == "" {
			// Rows predating link identities lack a stable key. Match their config, not a tag the next refresh may reuse.
			legacy := maps.Clone(node)
			delete(legacy, "tag")
			raw, _ := json.Marshal(legacy)
			refs[i] = subscriptionChainRef(sub.Id, string(raw))
		}
	}
	return refs
}

func indexSubscriptionRefs(refs map[string]string, nodes []any, ids []string) {
	for i, id := range ids {
		node, _ := nodes[i].(map[string]any)
		if tag, _ := node["tag"].(string); tag != "" && id != "" {
			refs[tag] = id
		}
	}
}

// ActiveOutboundCatalog keeps tags and opaque identities on the same refresh snapshot.
func (s *OutboundSubscriptionService) ActiveOutboundCatalog() ([]any, map[string]string, error) {
	refs := map[string]string{}
	before, after, err := s.activeOutboundLists(nil, refs)
	return append(before, after...), refs, err
}

func outboundRef(tag string, subs map[string]string) string {
	if ref := subs[tag]; ref != "" {
		return ref
	}
	return "out:" + tag
}

func validOutboundRef(ref string) bool {
	if tag, ok := strings.CutPrefix(ref, "out:"); ok {
		return strings.TrimSpace(tag) != ""
	}
	parts := strings.Split(ref, ":")
	if len(parts) != 3 || parts[0] != "sub" || len(parts[2]) != sha256.Size*2 {
		return false
	}
	id, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || id == 0 {
		return false
	}
	_, err = hex.DecodeString(parts[2])
	return err == nil
}

func nativeDialerTag(node map[string]any) string {
	stream, _ := node["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	parent, _ := sockopt["dialerProxy"].(string)
	return parent
}

func decodeChainNodes(raw []byte) ([]map[string]any, error) {
	var nodes []map[string]any
	if len(raw) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&nodes)
	return nodes, err
}

// An outbound may enter a pool through any member, including one currently offline.
func outboundChainEdges(nodes []map[string]any, chains, subs map[string]string, pools map[string][]string) map[string][]string {
	edges := make(map[string][]string)
	// Mihomo proxy and group names are scoped by the importer. A source-defined
	// group may select any of its nodes, even one that isn't selected right now.
	nativeNames := map[string]string{}
	for _, node := range nodes {
		if node["protocol"] != "mihomo" {
			continue
		}
		settings, _ := node["settings"].(map[string]any)
		proxy, _ := settings["proxy"].(map[string]any)
		name, _ := proxy["name"].(string)
		tag, _ := node["tag"].(string)
		if name != "" && tag != "" {
			nativeNames[name] = outboundRef(tag, subs)
		}
	}
	nativeRef := func(name string) string {
		if ref := nativeNames[name]; ref != "" {
			return ref
		}
		return "native:" + name
	}
	for _, node := range nodes {
		tag, _ := node["tag"].(string)
		if tag == "" {
			continue
		}
		child := outboundRef(tag, subs)
		if parent := nativeDialerTag(node); parent != "" {
			edges[child] = []string{outboundRef(parent, subs)}
		}
		if node["protocol"] != "mihomo" {
			continue
		}
		settings, _ := node["settings"].(map[string]any)
		proxy, _ := settings["proxy"].(map[string]any)
		if parent, _ := proxy["dialer-proxy"].(string); parent != "" {
			edges[child] = []string{nativeRef(parent)}
		}
		groups, _ := settings["groups"].([]any)
		for _, value := range groups {
			group, _ := value.(map[string]any)
			name, _ := group["name"].(string)
			members, _ := group["proxies"].([]any)
			if name == "" {
				continue
			}
			ref := nativeRef(name)
			if _, exists := edges[ref]; exists {
				continue
			}
			for _, member := range members {
				if value, ok := member.(string); ok {
					edges[ref] = append(edges[ref], nativeRef(value))
				}
			}
		}
	}
	for child, parent := range chains {
		edges[child] = []string{parent}
	}
	for tag, members := range pools {
		pool := outboundRef(tag, subs)
		for _, member := range members {
			edges[pool] = append(edges[pool], outboundRef(member, subs))
		}
	}
	return edges
}

func findChainCycles(edges map[string][]string) (cycle []string, blocked map[string]bool) {
	visiting := make(map[string]int)
	done := make(map[string]bool)
	blocked = make(map[string]bool)
	var stack []string
	var visit func(string)
	visit = func(node string) {
		if start, ok := visiting[node]; ok {
			if cycle == nil {
				cycle = append(slices.Clone(stack[start:]), node)
			}
			for _, entry := range stack[start:] {
				blocked[entry] = true
			}
			return
		}
		if done[node] {
			return
		}
		visiting[node] = len(stack)
		stack = append(stack, node)
		for _, parent := range edges[node] {
			visit(parent)
		}
		stack = stack[:len(stack)-1]
		delete(visiting, node)
		done[node] = true
	}
	for _, node := range slices.Sorted(maps.Keys(edges)) {
		visit(node)
	}
	return cycle, blocked
}

// ValidateOutboundPoolChainMembers checks proposed membership inside the caller's write transaction.
func ValidateOutboundPoolChainMembers(tx *gorm.DB, pools map[string][]string) error {
	var template model.Setting
	if err := tx.Where("key = ?", "xrayTemplateConfig").Find(&template).Error; err != nil {
		return err
	}
	return validateStoredChainEdges(tx, template.Value, pools)
}

func storedChainEdges(tx *gorm.DB, template string, pools map[string][]string) (map[string][]string, map[string]string, error) {
	if !strings.Contains(template, `"xuiOutboundChains"`) && !strings.Contains(template, `"dialerProxy"`) {
		return nil, nil, nil
	}
	var meta struct {
		outboundChainTemplate
		Outbounds json.RawMessage `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(template), &meta); err != nil {
		return nil, nil, fmt.Errorf("invalid outbound chains: %w", err)
	}
	for child, parent := range meta.Chains {
		if !validOutboundRef(child) || !validOutboundRef(parent) {
			return nil, nil, fmt.Errorf("invalid outbound chain reference: %q -> %q", child, parent)
		}
	}
	nodes, err := decodeChainNodes(meta.Outbounds)
	if err != nil {
		return nil, nil, err
	}
	refs := map[string]string{}
	if tx != nil {
		// Use this transaction and the proposed template's tags. Calling the live
		// subscription service would read a different template during a rename.
		var subs []model.OutboundSubscription
		if err := tx.Select("id", "link_identities", "last_fetched_outbounds").Where("enabled = ?", true).Order("prepend desc, priority asc, id asc").Find(&subs).Error; err != nil {
			return nil, nil, err
		}
		used, err := knownPoolTags(tx)
		if err != nil {
			return nil, nil, err
		}
		for _, node := range nodes {
			if tag, _ := node["tag"].(string); tag != "" {
				used[tag] = true
			}
		}
		for _, sub := range subs {
			var stored []any
			if json.Unmarshal([]byte(sub.LastFetchedOutbounds), &stored) != nil {
				continue
			}
			ids := subscriptionNodeRefs(&sub, stored)
			stored = dedupeSubscriptionOutboundList(stored, used)
			indexSubscriptionRefs(refs, stored, ids)
			for _, item := range stored {
				if node, ok := item.(map[string]any); ok {
					nodes = append(nodes, node)
				}
			}
		}
	}
	return outboundChainEdges(nodes, meta.Chains, refs, pools), refs, nil
}

func validateStoredChainEdges(tx *gorm.DB, template string, pools map[string][]string) error {
	edges, _, err := storedChainEdges(tx, template, pools)
	if err != nil {
		return err
	}
	return rejectChainCycles(edges)
}

func rejectChainCycles(edges map[string][]string) error {
	if cycle, _ := findChainCycles(edges); len(cycle) > 0 {
		return fmt.Errorf("outbound chain cycle: %s", strings.Join(cycle, " -> "))
	}
	return nil
}

// PruneRegionalPoolCycles retains every region candidate that can be selected without feeding traffic back into its own pool.
func PruneRegionalPoolCycles(tx *gorm.DB, pools map[string][]string, regionalTags map[string]bool) error {
	if len(regionalTags) == 0 {
		return nil
	}
	var template model.Setting
	if err := tx.Where("key = ?", "xrayTemplateConfig").Find(&template).Error; err != nil {
		return err
	}
	fixed := maps.Clone(pools)
	for tag, regional := range regionalTags {
		if regional {
			delete(fixed, tag)
		}
	}
	edges, refs, err := storedChainEdges(tx, template.Value, fixed)
	if err != nil || edges == nil {
		return err
	}
	if err := rejectChainCycles(edges); err != nil {
		return err
	}
	dependents := map[string][]string{}
	for child, parents := range edges {
		for _, parent := range parents {
			dependents[parent] = append(dependents[parent], child)
		}
	}
	for _, tag := range slices.Sorted(maps.Keys(regionalTags)) {
		if !regionalTags[tag] {
			continue
		}
		pool := outboundRef(tag, refs)
		reachesPool := map[string]bool{pool: true}
		queue := []string{pool}
		for i := 0; i < len(queue); i++ {
			for _, child := range dependents[queue[i]] {
				if !reachesPool[child] {
					reachesPool[child] = true
					queue = append(queue, child)
				}
			}
		}
		members := slices.DeleteFunc(slices.Clone(pools[tag]), func(member string) bool { return reachesPool[outboundRef(member, refs)] })
		pools[tag] = members
		for _, member := range members {
			ref := outboundRef(member, refs)
			dependents[ref] = append(dependents[ref], pool)
		}
	}
	return nil
}

func hasOutboundChainSettings(template string) bool {
	return strings.Contains(template, `"xuiOutboundChains"`) || strings.Contains(template, `"dialerProxy"`)
}

func checkOutboundChainTemplate(tx *gorm.DB, template string) error {
	if !hasOutboundChainSettings(template) {
		return nil
	}
	var pools map[string][]string
	if tx != nil {
		var err error
		pools, err = OutboundPoolChainMembers(tx)
		if err != nil {
			return err
		}
	}
	return validateStoredChainEdges(tx, template, pools)
}

func (s *XraySettingService) saveOutboundChainTemplate(template string) error {
	if !hasOutboundChainSettings(template) && !needsPoolTagValidation(template) {
		return s.saveSetting("xrayTemplateConfig", template)
	}
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		if _, err := lockPoolPolicy(tx); err != nil {
			return err
		}
		if err := checkOutboundChainTemplate(tx, template); err != nil {
			return err
		}
		if err := checkPoolTemplateTagsTx(tx, template); err != nil {
			return err
		}
		var stored model.Setting
		return tx.Where("key = ?", "xrayTemplateConfig").Assign(model.Setting{Key: "xrayTemplateConfig", Value: template}).FirstOrCreate(&stored).Error
	})
}

func chainObject(node map[string]any, key string) map[string]any {
	original, _ := node[key].(map[string]any)
	obj := maps.Clone(original)
	if obj == nil {
		obj = map[string]any{}
	}
	node[key] = obj
	return obj
}

func blockedChainNode(tag string) map[string]any {
	return map[string]any{"tag": tag, "protocol": "blackhole", "settings": map[string]any{}}
}

func applyOutboundChains(cfg *xray.Config, template string, subs map[string]string, pools map[string][]string) error {
	if !strings.Contains(template, `"xuiOutboundChains"`) {
		return nil
	}
	var meta outboundChainTemplate
	if err := json.Unmarshal([]byte(template), &meta); err != nil {
		return err
	}
	if len(meta.Chains) == 0 {
		return nil
	}
	nodes, err := decodeChainNodes(cfg.OutboundConfigs)
	if err != nil {
		return err
	}
	_, blocked := findChainCycles(outboundChainEdges(nodes, meta.Chains, subs, pools))
	nodes, err = scopePoolChainMembers(cfg, nodes, meta.Chains, blocked)
	if err != nil {
		return err
	}
	nodes, err = applyChainParents(cfg, nodes, meta.Chains, subs, blocked, pools)
	if err != nil {
		return err
	}
	cfg.OutboundConfigs, err = json.Marshal(nodes)
	return err
}
