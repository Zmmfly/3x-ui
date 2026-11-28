// Package mihomo turns native subscription nodes into authenticated loopback
// Xray outbounds. One Shadowsocks 2022 listener carries every node's TCP and
// UDP traffic; each node has a separate key and inbound-user routing rule.
package mihomo

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/mhsanaei/3x-ui/v3/internal/clashsub"
)

const method = "2022-blake3-aes-128-gcm"

var (
	internalName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
	parentName   = regexp.MustCompile(`^xui-parent-[0-9a-f]{64}$`)
)

type blueprint struct {
	Proxies map[string]map[string]any
	Groups  map[string]map[string]any
	Users   map[string]bool
}

type node struct {
	index int
	tag   string
	name  string
}

// Plan is an immutable candidate shared between config rendering and process
// activation. It is never serialized into the Xray configuration.
type Plan struct {
	id               [sha256.Size]byte
	port             int
	key              string
	users            map[string]string
	document         []byte
	readyText        string
	bindErrorText    string
	restrictCommands bool
	unavailable      map[string]string
	stateNodes       map[string]string // adapter name to private, stable directory name
}

func addNamed(dst map[string]map[string]any, obj map[string]any) (string, error) {
	name, _ := obj["name"].(string)
	if !internalName.MatchString(name) {
		return "", fmt.Errorf("invalid Mihomo internal name %q", name)
	}
	if old, exists := dst[name]; exists && !reflect.DeepEqual(old, obj) {
		return "", fmt.Errorf("Mihomo name %q has conflicting definitions", name)
	}
	dst[name] = obj
	return name, nil
}

func collect(raw []json.RawMessage) (*blueprint, []node, error) {
	var bp *blueprint
	var nodes []node
	for i, ob := range raw {
		var header struct {
			Protocol string `json:"protocol"`
			Tag      string `json:"tag"`
		}
		if err := json.Unmarshal(ob, &header); err != nil {
			return nil, nil, err
		}
		if header.Protocol != clashsub.Protocol {
			continue
		}
		var native struct {
			Settings clashsub.Settings `json:"settings"`
		}
		decoder := json.NewDecoder(bytes.NewReader(ob))
		decoder.UseNumber()
		if err := decoder.Decode(&native); err != nil {
			return nil, nil, fmt.Errorf("Mihomo outbound %d: %w", i, err)
		}
		if bp == nil {
			bp = &blueprint{Proxies: make(map[string]map[string]any), Groups: make(map[string]map[string]any), Users: make(map[string]bool)}
		}
		s := native.Settings
		if err := clashsub.NormalizeProxy(s.Proxy); err != nil {
			return nil, nil, fmt.Errorf("Mihomo outbound %d: %w", i, err)
		}
		if _, ok := s.Proxy["type"].(string); !ok {
			return nil, nil, fmt.Errorf("Mihomo outbound %d: missing native proxy type", i)
		}
		if upstream := s.UpstreamProxy; upstream != nil {
			// Only runtime-generated, authenticated local adapters may bridge a
			// native proxy's dialer back into an explicitly selected Xray exit.
			name, _ := upstream["name"].(string)
			port, portErr := strconv.Atoi(fmt.Sprint(upstream["port"]))
			password, _ := upstream["password"].(string)
			if !parentName.MatchString(name) || upstream["type"] != "ss" || upstream["server"] != "127.0.0.1" ||
				upstream["cipher"] != method || upstream["udp"] != true || password == "" || portErr != nil || port < 1 || port > 65535 {
				return nil, nil, fmt.Errorf("Mihomo outbound %d: invalid parent bridge", i)
			}
			parent := map[string]any{
				"name": name, "type": "ss", "server": "127.0.0.1", "port": port,
				"cipher": method, "password": password, "udp": true,
			}
			if _, err := addNamed(bp.Proxies, parent); err != nil {
				return nil, nil, err
			}
			s.Proxy["dialer-proxy"] = name
		}
		name, err := addNamed(bp.Proxies, s.Proxy)
		if err != nil {
			return nil, nil, err
		}
		for _, group := range s.Groups {
			if _, err := addNamed(bp.Groups, group); err != nil {
				return nil, nil, err
			}
		}
		bp.Users[name] = true
		nodes = append(nodes, node{i, header.Tag, name})
	}
	return bp, nodes, nil
}

func sortedDefinitions(defs map[string]map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(defs))
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		out = append(out, defs[name])
	}
	return out
}

func freshKey() string {
	var key [16]byte
	_, _ = rand.Read(key[:])
	return base64.StdEncoding.EncodeToString(key[:])
}

func newPlan(bp *blueprint, id [sha256.Size]byte, port int, forRuntime bool) (*Plan, error) {
	users := make(map[string]string, len(bp.Users))
	rules := make([]string, 0, len(bp.Users)+1)
	for _, name := range slices.Sorted(maps.Keys(bp.Users)) {
		users[name] = freshKey()
		rules = append(rules, "IN-USER,"+name+","+name)
	}
	key := freshKey()
	listenerName := "xui-" + rand.Text()
	proxies := sortedDefinitions(bp.Proxies)
	stateNodes := make(map[string]string)
	unavailable := make(map[string]string)
	restrictCommands := false
	canOpenRawSocket := sync.OnceValue(canOpenRawIP)
	for i, proxy := range proxies {
		typ, _ := proxy["type"].(string)
		if forRuntime && usesFakeTCP(proxy) {
			name := proxy["name"].(string)
			if reason := fakeTCPUnavailable(proxy, canOpenRawSocket); reason != "" {
				// Keep the native name so dependants also fail closed, without
				// aborting unrelated nodes in the same subscription.
				proxies[i] = map[string]any{"name": name, "type": "reject"}
				unavailable[name] = reason
			} else {
				restrictCommands = true
			}
		}
		switch typ {
		case "tailscale", "zerotier", "easytier":
			// Scope identities to the source's stable internal name and protocol.
			// A subscription path or a derived pool member cannot select
			// another adapter's state.
			name := proxy["name"].(string)
			digest := sha256.Sum256([]byte(typ + "\x00" + name))
			stateNodes[name] = fmt.Sprintf("%x", digest[:16])
			proxies[i] = maps.Clone(proxy)
			proxies[i]["state-dir"] = filepath.Join("nodes", stateNodes[name])
		}
	}
	document, err := json.Marshal(map[string]any{
		"mode": "rule", "log-level": "info", "find-process-mode": "off", "ipv6": true,
		"listeners": []map[string]any{{
			"name": listenerName, "type": "shadowsocks", "listen": "127.0.0.1", "port": port,
			"udp": true, "cipher": method, "password": key, "users": users,
		}},
		"proxies": proxies, "proxy-groups": sortedDefinitions(bp.Groups),
		"rules": append(rules, "MATCH,REJECT"),
	})
	if err != nil {
		return nil, err
	}
	return &Plan{
		id: id, port: port, key: key, users: users, document: document, stateNodes: stateNodes,
		restrictCommands: restrictCommands, unavailable: unavailable,
		readyText:     fmt.Sprintf("ShadowSocks[%s] proxy listening at: 127.0.0.1:%d", listenerName, port),
		bindErrorText: "Listener " + listenerName + " listen err:",
	}, nil
}

func availablePort() (int, error) {
	var lc net.ListenConfig
	var lastErr error
	for range 16 {
		ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		addr := ln.Addr().(*net.TCPAddr)
		udp, err := lc.ListenPacket(context.Background(), "udp4", addr.String())
		_ = ln.Close()
		if err == nil {
			_ = udp.Close()
			return addr.Port, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			return 0, err
		}
		lastErr = err
	}
	return 0, lastErr
}

// Compile substitutes actual Xray outbounds in their original order. A preview
// never runs a subprocess. A different desired set gets fresh credentials and
// a different endpoint, so a failed update cannot corrupt the active bridge.
func (m *Manager) Compile(outbounds []byte) ([]byte, *Plan, error) {
	if len(bytes.TrimSpace(outbounds)) == 0 {
		return outbounds, nil, nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(outbounds, &raw); err != nil {
		return nil, nil, err
	}
	bp, nodes, err := collect(raw)
	if err != nil || bp == nil {
		return outbounds, nil, err
	}
	encoded, err := json.Marshal(bp)
	if err != nil {
		return nil, nil, err
	}
	plan, err := m.planFor(bp, sha256.Sum256(encoded))
	if err != nil {
		return nil, nil, err
	}
	for _, node := range nodes {
		if strings.TrimSpace(node.tag) == "" {
			return nil, nil, fmt.Errorf("Mihomo outbound %d: missing Xray tag", node.index)
		}
		raw[node.index], err = json.Marshal(plan.outbound(node.tag, node.name))
		if err != nil {
			return nil, nil, err
		}
	}
	out, err := json.Marshal(raw)
	return out, plan, err
}

func (p *Plan) outbound(tag, name string) map[string]any {
	return map[string]any{
		"tag": tag, "protocol": "shadowsocks",
		"settings": map[string]any{
			"address": "127.0.0.1", "port": p.port,
			"method": method, "password": p.key + ":" + p.users[name],
		},
	}
}

// ActiveOutbound returns an Xray handler for a live node without changing the
// bridge. The normal manual probe and its dialer dependencies must use the
// active listener, never a new preview endpoint that has not been applied.
func (m *Manager) ActiveOutbound(ob map[string]any) (map[string]any, error) {
	tag, _ := ob["tag"].(string)
	settings, _ := ob["settings"].(map[string]any)
	proxy, _ := settings["proxy"].(map[string]any)
	name, _ := proxy["name"].(string)
	m.mu.Lock()
	defer m.mu.Unlock()
	if tag == "" || m.active == nil || !m.active.alive() || m.active.plan.users[name] == "" {
		return nil, errors.New("Mihomo node is not active")
	}
	if reason := m.active.plan.unavailable[name]; reason != "" {
		// Keep an explicit refusing outbound for dependency-only contexts.
		// The core must not resolve a missing parent through its default route.
		return map[string]any{"tag": tag, "protocol": "blackhole"}, errors.New(reason)
	}
	return m.active.plan.outbound(tag, name), nil
}

// Validate uses the packaged native core in config-test mode before updating
// a stored subscription. The probe validates all dependencies in one document.
func Validate(outbounds []json.RawMessage) error {
	bp, _, err := collect(outbounds)
	if err != nil || bp == nil {
		return err
	}
	plan, err := newPlan(bp, [sha256.Size]byte{}, 1, false)
	if err != nil {
		return err
	}
	return validateDocument(plan.document)
}
