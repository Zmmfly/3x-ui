package clashsub

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/metacubex/tls"
)

var managedNodeName = regexp.MustCompile("^(xui-clash-[0-9a-f]{24}|xui-chain-adapter-[0-9a-f]{64})$")

// Mihomo's proxy decoder uses both EqualFold and an underscore-to-hyphen
// replacer. Normalize only options we inspect, leaving opaque user maps such
// as HTTP headers and protocol-specific parameters as supplied.
func canonicalFields(options map[string]any, fields ...string) error {
	for key, value := range options {
		spelling := strings.ReplaceAll(key, "_", "-")
		for _, field := range fields {
			if key == field || !strings.EqualFold(spelling, field) {
				continue
			}
			if _, exists := options[field]; exists {
				return fmt.Errorf("multiple spellings of option %q", field)
			}
			options[field] = value
			delete(options, key)
			break
		}
	}
	return nil
}

func optionMap(parent map[string]any, key string) map[string]any {
	m, _ := parent[key].(map[string]any)
	return m
}

// The core tries inline credentials first and falls back to reading and
// monitoring local files. Require the effective pair to pass its in-memory
// parser, including XHTTP's independent download overrides.
func inlineTLSPair(options, defaults map[string]any) error {
	if err := canonicalFields(options, "certificate", "private-key"); err != nil {
		return err
	}
	credential := func(key string) (string, bool) {
		value := options[key]
		if value == nil {
			value = defaults[key]
		}
		if value == nil {
			return "", true
		}
		s, ok := value.(string)
		return s, ok
	}
	cert, certOK := credential("certificate")
	key, keyOK := credential("private-key")
	if certOK && keyOK {
		if cert == "" && key == "" {
			return nil
		}
		if _, err := tls.X509KeyPair([]byte(cert), []byte(key)); err == nil {
			return nil
		}
	}
	return errors.New("client certificate and private key must be a matching inline PEM pair")
}

// NormalizeProxy confines the imported configuration to an outbound role.
// The core remains responsible for protocol-specific decoding and validation.
func NormalizeProxy(proxy map[string]any) error {
	if err := canonicalFields(proxy, "name", "server", "port", "ports", "dialer-proxy", "interface-name", "routing-mark", "obfs-protocol", "protocol", "private-key", "certificate", "realm-opts", "obfs-opts", "plugin-opts", "xhttp-opts", "dns"); err != nil {
		return err
	}
	name, _ := proxy["name"].(string)
	if !managedNodeName.MatchString(name) {
		return errors.New("invalid managed Clash node name")
	}
	delete(proxy, "interface-name")
	delete(proxy, "routing-mark")
	kind, _ := proxy["type"].(string)
	switch kind {
	case "ssh":
		// The SSH adapter reads a file only when its value lacks this marker;
		// Mihomo validates the actual key and passphrase without a fallback.
		if v := proxy["private-key"]; v != nil && v != "" {
			key, ok := v.(string)
			if !ok || !strings.Contains(key, "PRIVATE KEY") {
				return errors.New("SSH private key must be supplied inline")
			}
		}
	case "wireguard", "masque":
		// These adapters decode private-key as protocol-specific binary data.
	case "rematch":
		return errors.New("rematch requires the source profile's routing rules")
	default:
		if err := inlineTLSPair(proxy, nil); err != nil {
			return err
		}
	}
	for _, field := range []string{"realm-opts", "obfs-opts", "plugin-opts"} {
		if err := inlineTLSPair(optionMap(proxy, field), nil); err != nil {
			return err
		}
	}
	xhttp := optionMap(proxy, "xhttp-opts")
	if err := canonicalFields(xhttp, "download-settings"); err != nil {
		return err
	}
	if download := optionMap(xhttp, "download-settings"); download != nil {
		if err := inlineTLSPair(download, proxy); err != nil {
			return err
		}
	}
	switch kind {
	case "wireguard", "openvpn", "masque", "zerotier":
		if err := rejectHostDNS(proxy["dns"]); err != nil {
			return err
		}
	}
	return normalizeOverlayOptions(proxy)
}

func rejectHostDNS(value any) error {
	switch v := value.(type) {
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "system" || strings.HasPrefix(s, "system:") || strings.HasPrefix(s, "dhcp:") {
			return errors.New("outbound DNS requires a remote resolver, not a host interface")
		}
	case []any:
		for _, item := range v {
			if err := rejectHostDNS(item); err != nil {
				return err
			}
		}
	case []string:
		for _, item := range v {
			if err := rejectHostDNS(item); err != nil {
				return err
			}
		}
	}
	return nil
}
