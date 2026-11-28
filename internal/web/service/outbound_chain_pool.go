package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const scopedMemberPrefix = poolInternalPrefix + "chain-member-"

// OutboundPoolMemberOrigin attributes a pool-scoped handler's bytes to its underlying node.
func OutboundPoolMemberOrigin(tag string) (string, bool) {
	suffix, ok := strings.CutPrefix(tag, scopedMemberPrefix)
	if !ok {
		return "", false
	}
	pool, encoded, ok := strings.Cut(suffix, "-")
	if !ok {
		return "", false
	}
	id, err := strconv.Atoi(pool)
	if err != nil || id <= 0 {
		return "", false
	}
	origin, err := base64.RawURLEncoding.DecodeString(encoded)
	return string(origin), err == nil && len(origin) > 0
}

func poolMemberRuleOwner(rule string) (string, string) {
	suffix, ok := strings.CutPrefix(rule, "_xui-egress-pool-")
	if !ok {
		return "", ""
	}
	pool, slot, ok := strings.Cut(suffix, "-member-")
	if !ok {
		return "", ""
	}
	id, err := strconv.Atoi(pool)
	index, slotErr := strconv.Atoi(slot)
	if err != nil || slotErr != nil || id <= 0 || index < 0 {
		return "", ""
	}
	return "xui-pool-" + pool, pool
}

func scopePoolChainMembers(cfg *xray.Config, nodes []map[string]any, chains map[string]string, blocked map[string]bool) ([]map[string]any, error) {
	var hasPool bool
	for ref := range chains {
		if strings.HasPrefix(ref, "out:xui-pool-") {
			hasPool = true
			break
		}
	}
	if !hasPool {
		return nodes, nil
	}
	router, err := chainRouter(cfg.RouterConfig)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]map[string]any, len(nodes))
	for _, node := range nodes {
		tag, _ := node["tag"].(string)
		existing[tag] = node
	}
	rules, _ := router["rules"].([]any)
	cloned := make(map[string]bool)
	for _, item := range rules {
		rule, _ := item.(map[string]any)
		ruleTag, _ := rule["ruleTag"].(string)
		pool, id := poolMemberRuleOwner(ruleTag)
		parent, managed := chains["out:"+pool]
		if pool == "" || !managed {
			continue
		}
		member, _ := rule["outboundTag"].(string)
		original := existing[member]
		if original == nil {
			return nil, fmt.Errorf("outbound pool %q references missing member %q", pool, member)
		}
		tag := scopedMemberPrefix + id + "-" + base64.RawURLEncoding.EncodeToString([]byte(member))
		if existing[tag] != nil {
			return nil, fmt.Errorf("outbound tag %q conflicts with a pool chain handler", tag)
		}
		rule["outboundTag"] = tag
		if cloned[tag] {
			continue
		}
		cloned[tag] = true
		// Each clone copies the nested maps it changes, sharing the member's immutable protocol settings.
		clone := maps.Clone(original)
		clone["tag"] = tag
		if protocol, _ := clone["protocol"].(string); strings.EqualFold(protocol, "mihomo") {
			settings := chainObject(clone, "settings")
			if _, ok := settings["proxy"].(map[string]any); !ok {
				return nil, fmt.Errorf("Mihomo pool member %q has no proxy", member)
			}
			chainObject(settings, "proxy")["name"] = fmt.Sprintf("xui-chain-adapter-%x", sha256.Sum256([]byte(tag)))
		}
		nodes = append(nodes, clone)
		chains["out:"+tag] = parent
		if blocked["out:"+pool] {
			blocked["out:"+tag] = true
		}
	}
	if len(cloned) > 0 {
		cfg.RouterConfig, err = json.Marshal(router)
	}
	return nodes, err
}

func applyChainParents(cfg *xray.Config, nodes []map[string]any, chains, subRefs map[string]string, blocked map[string]bool, pools map[string][]string) ([]map[string]any, error) {
	tags := make(map[string]string, len(nodes))
	for _, node := range nodes {
		tag, _ := node["tag"].(string)
		if tag != "" {
			tags[outboundRef(tag, subRefs)] = tag
		}
	}
	parents := make(map[string]bool)
	for _, node := range nodes {
		tag, _ := node["tag"].(string)
		child := outboundRef(tag, subRefs)
		parent := tags[chains[child]]
		protocol, _ := node["protocol"].(string)
		if strings.EqualFold(protocol, "mihomo") && parent != "" && !blocked[child] {
			parents[parent] = true
		}
	}
	adapters, err := installChainCallbacks(cfg, parents)
	if err != nil {
		return nil, err
	}
	for i, node := range nodes {
		tag, _ := node["tag"].(string)
		child := outboundRef(tag, subRefs)
		parent, ok := chains[child]
		if !ok {
			continue
		}
		if _, isPool := pools[tag]; isPool {
			continue
		}
		parentTag := tags[parent]
		if parentTag == "" || blocked[child] {
			nodes[i] = blockedChainNode(tag)
			continue
		}
		protocol, _ := node["protocol"].(string)
		if strings.EqualFold(protocol, "mihomo") {
			chainObject(node, "settings")["upstreamProxy"] = maps.Clone(adapters[parentTag])
		} else {
			chainObject(chainObject(node, "streamSettings"), "sockopt")["dialerProxy"] = parentTag
		}
	}
	return nodes, nil
}
