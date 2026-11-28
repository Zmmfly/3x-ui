package clashsub

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/metacubex/mihomo/common/structure"
)

var overlayDecoder = structure.NewDecoder(structure.Option{TagName: "proxy", WeaklyTypedInput: true})

// Overlay clients keep identities on disk. Only the managed node name can
// select that directory, including when normalizing a stored or cloned node.
func normalizeOverlayOptions(proxy map[string]any) error {
	kind, _ := proxy["type"].(string)
	switch kind {
	case "easytier", "zerotier", "tailscale":
	default:
		return nil
	}
	name, _ := proxy["name"].(string)
	if !managedNodeName.MatchString(name) {
		return errors.New("invalid managed overlay node name")
	}
	if err := canonicalFields(proxy, "state-dir"); err != nil {
		return err
	}
	switch kind {
	case "easytier":
		if err := normalizeEasyTier(proxy); err != nil {
			return err
		}
		proxy["instance-name"] = name
	case "zerotier":
		if err := normalizeZeroTier(proxy); err != nil {
			return err
		}
	case "tailscale":
		if err := canonicalFields(proxy, "control-url"); err != nil {
			return err
		}
		if raw := proxy["control-url"]; raw != nil && raw != "" {
			value, _ := raw.(string)
			u, err := url.Parse(value)
			if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return errors.New("Tailscale control-url requires an HTTP or HTTPS endpoint")
			}
		}
	}
	proxy["state-dir"] = "nodes/" + name
	return nil
}

func normalizeEasyTier(proxy map[string]any) error {
	if err := canonicalFields(proxy, "instance-name", "peers", "listeners", "no-listener", "mapped-listeners", "proxy-networks", "enable-exit-node", "private-mode", "disable-kcp-input", "disable-quic-input", "local-private-key", "local-public-key"); err != nil {
		return err
	}
	var options struct {
		Peers           []string `proxy:"peers,omitempty"`
		Listeners       []string `proxy:"listeners,omitempty"`
		MappedListeners []string `proxy:"mapped-listeners,omitempty"`
		ProxyNetworks   []string `proxy:"proxy-networks,omitempty"`
		NoListener      *bool    `proxy:"no-listener,omitempty"`
		EnableExitNode  bool     `proxy:"enable-exit-node,omitempty"`
	}
	if err := overlayDecoder.Decode(proxy, &options); err != nil {
		return errors.New("invalid EasyTier outbound options")
	}
	if len(options.Listeners) != 0 || len(options.MappedListeners) != 0 || options.NoListener != nil && !*options.NoListener {
		return errors.New("EasyTier outbound cannot publish listeners")
	}
	if options.EnableExitNode || len(options.ProxyNetworks) != 0 {
		return errors.New("EasyTier outbound cannot provide exit or subnet routes")
	}
	for _, field := range []string{"local-private-key", "local-public-key"} {
		if value := proxy[field]; value != nil && value != "" {
			encoded, _ := value.(string)
			key, err := base64.StdEncoding.Strict().DecodeString(encoded)
			if err != nil || len(key) != 32 || strings.ContainsAny(encoded, "\r\n") {
				return fmt.Errorf("EasyTier %s requires an inline Base64 X25519 key", field)
			}
		}
	}
	for _, peer := range options.Peers {
		u, err := url.Parse(strings.TrimSpace(peer))
		if err != nil || u.Hostname() == "" {
			return errors.New("EasyTier peer requires a network endpoint")
		}
		switch u.Scheme {
		case "tcp", "udp", "ws", "wss", "wg", "quic", "http", "https", "txt", "srv":
		default:
			return errors.New("EasyTier peer requires a network transport")
		}
	}
	// The native KCP/QUIC proxy options select outgoing transports. Their
	// independent input flags control whether other members may use us.
	proxy["no-listener"] = true
	proxy["private-mode"] = true
	proxy["disable-kcp-input"] = true
	proxy["disable-quic-input"] = true
	proxy["enable-exit-node"] = false
	return nil
}

func normalizeZeroTier(proxy map[string]any) error {
	if err := canonicalFields(proxy, "planet", "primary-port", "secondary-port", "remote-trace-target", "remote-trace-level"); err != nil {
		return err
	}
	var options struct {
		Planet        string `proxy:"planet,omitempty"`
		PrimaryPort   int    `proxy:"primary-port,omitempty"`
		SecondaryPort int    `proxy:"secondary-port,omitempty"`
		TraceTarget   string `proxy:"remote-trace-target,omitempty"`
		TraceLevel    uint64 `proxy:"remote-trace-level,omitempty"`
	}
	if err := overlayDecoder.Decode(proxy, &options); err != nil {
		return errors.New("invalid ZeroTier outbound options")
	}
	if options.Planet != "" {
		return errors.New("ZeroTier planet requires a local file")
	}
	if options.PrimaryPort != 0 || options.SecondaryPort != 0 && options.SecondaryPort != -1 {
		return errors.New("ZeroTier outbound requires ephemeral UDP ports or a disabled secondary port")
	}
	if options.TraceTarget != "" || options.TraceLevel != 0 {
		return errors.New("ZeroTier outbound cannot publish remote traces")
	}
	return nil
}

// RewriteOverlayDNS resolves the proxy names in Mihomo's ts:// and et://
// nameservers. The four adapters below install themselves as the dialer for
// ordinary nameservers, but the special schemes use a global registry by name.
func RewriteOverlayDNS(proxy map[string]any, resolve func(kind, name string) (string, error)) error {
	switch proxy["type"] {
	case "wireguard", "openvpn", "masque", "zerotier":
	default:
		return nil
	}
	if err := canonicalFields(proxy, "dns"); err != nil {
		return err
	}
	if proxy["dns"] == nil {
		return nil
	}
	var options struct {
		DNS []string `proxy:"dns,omitempty"`
	}
	if err := overlayDecoder.Decode(proxy, &options); err != nil {
		return errors.New("outbound DNS requires a list of resolvers")
	}
	changed := false
	for i, raw := range options.DNS {
		scheme, rest, ok := strings.Cut(raw, "://")
		if !ok {
			continue
		}
		var kind string
		switch strings.ToLower(scheme) {
		case "ts", "tailscale":
			kind = "tailscale"
		case "et", "easytier":
			kind = "easytier"
		default:
			continue
		}
		// The host is a display name, so accept URI-escaped or literal
		// Unicode and spaces before replacing it with the managed name.
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		name, err := url.PathUnescape(rest[:end])
		if err != nil || name == "" || strings.Contains(rest[:end], "@") {
			return errors.New("overlay DNS requires a named proxy")
		}
		replacement, err := resolve(kind, name)
		if err != nil {
			return fmt.Errorf("%s DNS: %w", kind, err)
		}
		if replacement != name {
			options.DNS[i] = scheme + "://" + replacement + rest[end:]
			changed = true
		}
	}
	if changed {
		proxy["dns"] = options.DNS
	}
	return nil
}
