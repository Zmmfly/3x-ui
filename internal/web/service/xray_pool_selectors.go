package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Xray matches outbound selectors by prefix, including "" (all handlers).
// Private tickets are implementation details: exposing them to an existing
// balancer could send previously unrelated traffic into a pool or blackhole.
func protectPoolSelector(section map[string]any, key string, originalTags []string, live bool) (bool, error) {
	private := ""
	if live {
		private = poolInternalPrefix
	}
	return protectGeneratedSelector(section, key, originalTags, private, "xui-pool-")
}

// A core selector is a prefix, even when it looks like a complete tag. Expand
// only prefixes that would otherwise acquire generated handlers.
func protectGeneratedSelector(section map[string]any, key string, originalTags []string, privatePrefix, publicPrefix string) (bool, error) {
	var selectors []string
	switch list := section[key].(type) {
	case string:
		selectors = strings.Split(list, ",")
	case []any:
		for _, v := range list {
			s, ok := v.(string)
			if !ok {
				return false, fmt.Errorf("invalid non-string %s", key)
			}
			selectors = append(selectors, s)
		}
	default:
		return false, nil
	}
	changed := false
	var safe []string
	for _, prefix := range selectors {
		private := privatePrefix != "" && (strings.HasPrefix(privatePrefix, prefix) || strings.HasPrefix(prefix, privatePrefix))
		public := publicPrefix != "" && prefix != publicPrefix && strings.HasPrefix(publicPrefix, prefix)
		if !private && !public {
			safe = append(safe, prefix)
			continue
		}
		changed = true
		for _, tag := range originalTags {
			if tag == "" || !strings.HasPrefix(tag, prefix) {
				continue
			}
			if (privatePrefix != "" && strings.HasPrefix(privatePrefix, tag)) || (publicPrefix != "" && strings.HasPrefix(publicPrefix, tag)) {
				return false, fmt.Errorf("outbound tag %q is ambiguous with a generated outbound namespace in %s", tag, key)
			}
			safe = append(safe, tag)
		}
	}
	if !changed {
		return false, nil
	}
	if len(safe) == 0 {
		// Empty lists are invalid balancers. This reserved full prefix matches
		// no handler and retains the user's existing empty/fallback behavior.
		fallback := privatePrefix
		if fallback == "" {
			fallback = poolInternalPrefix
		}
		safe = []string{fallback + "no-candidates"}
	}
	slices.Sort(safe)
	section[key] = slices.Compact(safe)
	return true, nil
}

func poolObserver(raw []byte, originalTags []string, live bool) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var doc map[string]any
	if err := readPoolConfig(raw, &doc); err != nil {
		return nil, err
	}
	ok, err := protectPoolSelector(doc, "subjectSelector", originalTags, live)
	if err != nil || !ok {
		return raw, err
	}
	return json.Marshal(doc)
}

func existingPoolSelectorTags(cfg *xray.Config, outbounds map[string]bool) []string {
	tags := make([]string, 0, len(outbounds))
	for tag := range outbounds {
		tags = append(tags, tag)
	}
	// The core registers its API and reverse portals as handlers too.
	var api struct{ Tag string }
	if json.Unmarshal(cfg.API, &api) == nil && api.Tag != "" {
		tags = append(tags, api.Tag)
	}
	var reverse struct{ Portals []struct{ Tag string } }
	if json.Unmarshal(cfg.Reverse, &reverse) == nil {
		for _, p := range reverse.Portals {
			tags = append(tags, p.Tag)
		}
	}
	return tags
}
