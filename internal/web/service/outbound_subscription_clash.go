package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/metacubex/mihomo/common/utils"

	"github.com/mhsanaei/3x-ui/v3/internal/clashsub"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mihomo"
	"github.com/mhsanaei/3x-ui/v3/internal/util/link"
)

func isClashMediaType(contentType, path string) bool {
	path = strings.ToLower(path)
	return strings.Contains(strings.ToLower(contentType), "yaml") || strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml")
}

func previousClashNodes(sub *model.OutboundSubscription, tags map[string]string) []clashsub.Previous {
	byTag := make(map[string]string, len(tags))
	for id, tag := range tags {
		byTag[tag] = id
	}
	var rows []struct {
		Tag      string
		Protocol string
		Settings struct {
			Fingerprint string
			Parameters  string `json:"parametersFingerprint"`
			DisplayName string
		}
	}
	if json.Unmarshal([]byte(sub.LastFetchedOutbounds), &rows) != nil {
		return nil
	}
	var previous []clashsub.Previous
	for _, row := range rows {
		if row.Protocol == clashsub.Protocol && byTag[row.Tag] != "" {
			previous = append(previous, clashsub.Previous{Identity: byTag[row.Tag], Fingerprint: row.Settings.Fingerprint, Parameters: row.Settings.Parameters, DisplayName: row.Settings.DisplayName})
		}
	}
	return previous
}

// clashSubscription validates a complete candidate before fetchAndStore can
// replace the previous snapshot. Provider HTTP requests use the subscription's
// guarded transport, redirect policy, deadline and a shared response budget.
func (s *OutboundSubscriptionService) clashSubscription(ctx context.Context, sub *model.OutboundSubscription, cleanURL, documentURL string, body []byte, client *http.Client, userAgent string) (*subscriptionFetch, error) {
	remaining := maxOutboundSubscriptionBytes - int64(len(body))
	fetch := func(target string, headers http.Header) (clashsub.ProviderDocument, error) {
		safeURL, err := SanitizePublicHTTPURL(target, sub.AllowPrivate)
		if err != nil {
			return clashsub.ProviderDocument{}, WithoutRequestURL(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, safeURL, nil)
		if err != nil {
			return clashsub.ProviderDocument{}, WithoutRequestURL(err)
		}
		if headers != nil {
			req.Header = headers.Clone()
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", userAgent)
		}
		resp, err := client.Do(req)
		if err != nil {
			return clashsub.ProviderDocument{}, WithoutRequestURL(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return clashsub.ProviderDocument{}, fmt.Errorf("http %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
		remaining -= int64(len(data))
		if remaining < 0 {
			remaining = 0
			return clashsub.ProviderDocument{}, fmt.Errorf("%w (combined document and providers)", errOutboundSubscriptionBodyTooLarge)
		}
		return clashsub.ProviderDocument{URL: resp.Request.URL.String(), Body: data}, err
	}
	prev := make(map[string]string)
	if sub.LinkIdentities != "" {
		_ = json.Unmarshal([]byte(sub.LinkIdentities), &prev)
	}
	nodes, err := clashsub.Parse(ctx, body, documentURL, sub.Id, link.MaxSubscriptionOutbounds, fetch, previousClashNodes(sub, prev))
	if err != nil {
		return nil, err
	}
	ownPorts := xrayOwnPorts()
	raw := make([]json.RawMessage, len(nodes))
	parsed := make([]link.Outbound, len(nodes))
	ids := make([]string, len(nodes))
	for i, node := range nodes {
		if reason := refusedNativeTarget(node.Settings.Proxy, sub.AllowPrivate, ownPorts); reason != "" {
			return nil, fmt.Errorf("Clash node %.64q: %s", node.Settings.DisplayName, reason)
		}
		// Always include a stable suffix: a newly imported namesake must not
		// silently inherit the tag of a removed node, even after a restart.
		name := []rune(link.SlugRemark(node.Settings.DisplayName))
		if len(name) > 48 {
			name = name[:48]
		}
		hash := sha256.Sum256([]byte(node.Identity))
		label := fmt.Sprintf("%s-%x", string(name), hash[:6])
		ob := link.Outbound{"tag": label, "protocol": clashsub.Protocol, "settings": node.Settings}
		raw[i], err = json.Marshal(ob)
		if err != nil {
			return nil, err
		}
		parsed[i], ids[i] = ob, node.Identity
	}
	if err := mihomo.Validate(raw); err != nil {
		return nil, err
	}
	var reserved map[string]bool
	if sub.Id > 0 {
		reserved = s.reservedExternalTags(sub.Id)
	}
	assigned := assignStableTagsWithExternal(parsed, ids, prev, nil, sub.Id, sub.TagPrefix, reserved)
	identities := make(map[string]string, len(ids))
	outbounds := make([]any, len(parsed))
	for i := range parsed {
		identities[ids[i]] = assigned[i]
		outbounds[i] = map[string]any(parsed[i])
	}
	encoded, err := json.Marshal(identities)
	if err != nil {
		return nil, err
	}
	return &subscriptionFetch{url: cleanURL, identities: string(encoded), outbounds: outbounds}, nil
}

// Re-evaluate the whole dependency set if an operator turns off allowPrivate
// after an import. Removing individual nodes could leave dangling dialers.
func refusedClashSnapshot(outbounds []any, allowPrivate bool, ownPorts []string) string {
	for _, item := range outbounds {
		ob, _ := item.(map[string]any)
		if ob["protocol"] != clashsub.Protocol {
			continue
		}
		settings, _ := ob["settings"].(map[string]any)
		proxy, _ := settings["proxy"].(map[string]any)
		if len(proxy) == 0 || settings["upstreamProxy"] != nil {
			return "invalid stored native proxy"
		}
		if err := clashsub.NormalizeProxy(proxy); err != nil {
			return err.Error()
		}
		if reason := refusedNativeTarget(proxy, allowPrivate, ownPorts); reason != "" {
			return reason
		}
	}
	return ""
}

func protectedNativePort(value string, ownPorts []string) bool {
	if len(ownPorts) == 0 || value == "" || value == "*" {
		return false
	}
	// Hysteria v1 accepts arbitrarily many comma-separated ranges. Hysteria2
	// also accepts slash separators and brackets. Inspect every segment
	// independently rather than applying v2's maximum of 28 to the v1 syntax.
	for segment := range strings.SplitSeq(strings.ReplaceAll(value, ",", "/"), "/") {
		r, err := utils.NewUnsignedRange[uint16](segment)
		if err != nil {
			continue
		}
		for _, own := range ownPorts {
			p, err := strconv.ParseUint(own, 10, 16)
			if err == nil && r.Contains(uint16(p)) {
				return true
			}
		}
	}
	return false
}

func checkNativeAddress(address string, allowPrivate bool, ownPorts []string) string {
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" {
			return "invalid proxy endpoint URL"
		}
		address = u.Host
	}
	host := address
	if h, p, err := net.SplitHostPort(address); err == nil {
		host = h
		if protectedNativePort(p, ownPorts) {
			return "its port belongs to Xray's API or metrics listener"
		}
	}
	if !allowPrivate && namesInternalHost(host) {
		return "it connects to a private/internal address and allowPrivate is off"
	}
	return ""
}

func refusedNativeTarget(value any, allowPrivate bool, ownPorts []string) string {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			option := strings.ReplaceAll(key, "_", "-")
			switch {
			case nativeOptionIs(option, "server", "endpoint", "override-address", "control-url", "tcp-fallback-relay", "server-url"):
				if child != nil {
					address := fmt.Sprint(child)
					if address == "" {
						continue
					}
					if reason := checkNativeAddress(address, allowPrivate, ownPorts); reason != "" {
						return reason
					}
				}
			case nativeOptionIs(option, "port", "ports", "override-port"):
				if protectedNativePort(fmt.Sprint(child), ownPorts) {
					return "its port belongs to Xray's API or metrics listener"
				}
			case nativeOptionIs(option, "peers", "stun-servers", "realm-opts", "xhttp-opts", "download-settings"):
				if reason := refusedNativeTarget(child, allowPrivate, ownPorts); reason != "" {
					return reason
				}
			}
		}
	case string:
		// EasyTier peers and STUN servers are addresses rather than node maps.
		address := v
		for _, scheme := range []string{"stun:", "stuns:"} {
			if strings.HasPrefix(address, scheme) {
				address = strings.TrimPrefix(strings.TrimPrefix(address, scheme), "//")
				break
			}
		}
		return checkNativeAddress(address, allowPrivate, ownPorts)
	case []any:
		for _, child := range v {
			if reason := refusedNativeTarget(child, allowPrivate, ownPorts); reason != "" {
				return reason
			}
		}
	case []string:
		for _, child := range v {
			if reason := refusedNativeTarget(child, allowPrivate, ownPorts); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func nativeOptionIs(key string, options ...string) bool {
	for _, option := range options {
		if strings.EqualFold(key, option) {
			return true
		}
	}
	return false
}
