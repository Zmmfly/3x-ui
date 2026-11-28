package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const awgPeerRoutePrefix = "_xui-awg-peer-"

// Each socket has exactly one UDP peer destination. The parent resolves its
// hostname and transports the encrypted AWG handshake and application packets.
type awgPeerRoutes struct {
	cfg      *xray.Config
	used     map[int]bool
	live     map[string]int
	outgoing map[string]bool
	rules    []json.RawMessage
}

func newAWGPeerRoutes(cfg *xray.Config, outbounds []json.RawMessage) (*awgPeerRoutes, error) {
	r := &awgPeerRoutes{cfg: cfg, used: make(map[int]bool), live: make(map[string]int), outgoing: make(map[string]bool)}
	for _, in := range cfg.InboundConfigs {
		if strings.HasPrefix(in.Tag, awgPeerRoutePrefix) {
			return nil, fmt.Errorf("inbound %q conflicts with an AmneziaWG peer tunnel", in.Tag)
		}
		r.used[in.Port] = true
	}
	if p := currentXrayProcess(); p != nil && p.IsRunning() && p.GetConfig() != nil {
		for _, in := range p.GetConfig().InboundConfigs {
			if strings.HasPrefix(in.Tag, awgPeerRoutePrefix) {
				r.live[in.Tag] = in.Port
			}
		}
	}
	for _, raw := range outbounds {
		var ob struct{ Tag string }
		if err := json.Unmarshal(raw, &ob); err != nil {
			return nil, err
		}
		r.outgoing[ob.Tag] = true
	}
	return r, nil
}

func (r *awgPeerRoutes) port(tag string, first int) (int, error) {
	if live := r.live[tag]; live > 0 && !r.used[live] {
		r.used[live] = true
		return live, nil
	}
	for i := range 32 {
		port := 0
		if i == 0 && !r.used[first] {
			port = first
		}
		l, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			if port != 0 {
				continue
			}
			return 0, err
		}
		port = l.LocalAddr().(*net.UDPAddr).Port
		_ = l.Close()
		if !r.used[port] {
			r.used[port] = true
			return port, nil
		}
	}
	return 0, errors.New("no local UDP port available for an AmneziaWG peer")
}

// project gives the chained path its own SOCKS identity and device. While an
// update is pending, it cannot accidentally select the old directly dialed device.
func (r *awgPeerRoutes) project(inst *amneziawg.OutboundInstance, parent string) error {
	if !r.outgoing[parent] || parent == inst.Tag {
		return fmt.Errorf("AmneziaWG outbound %q has unavailable parent %q", inst.Tag, parent)
	}
	identity := sha256.Sum256([]byte(inst.Tag + "\x00" + parent))
	inst.Tag = fmt.Sprintf("%sdevice-%x", awgPeerRoutePrefix, identity)
	if r.outgoing[inst.Tag] {
		return fmt.Errorf("outbound %q conflicts with an AmneziaWG peer device", inst.Tag)
	}
	inst.PeerRelay = true
	// A cloned interface must never contend with the original's listen port.
	// Its source socket only exchanges packets with the local peer tunnels.
	inst.ListenPort = 0
	for i := range inst.Peers {
		peer := &inst.Peers[i]
		host, port, err := net.SplitHostPort(peer.Endpoint)
		if err != nil || host == "" {
			return fmt.Errorf("invalid AmneziaWG peer endpoint %q", peer.Endpoint)
		}
		target, err := strconv.ParseUint(port, 10, 16)
		if err != nil || target == 0 {
			return fmt.Errorf("invalid AmneziaWG peer port in %q", peer.Endpoint)
		}
		key := sha256.Sum256([]byte(inst.Tag + "\x00" + peer.PublicKey + "\x00" + peer.Endpoint))
		tag := fmt.Sprintf("%s%x", awgPeerRoutePrefix, key)
		local, err := r.port(tag, 20000+int(binary.BigEndian.Uint16(key[:2]))%40000)
		if err != nil {
			return err
		}
		settings, _ := json.Marshal(map[string]any{"allowedNetwork": "udp", "rewriteAddress": host, "rewritePort": target})
		r.cfg.InboundConfigs = append(r.cfg.InboundConfigs, xray.InboundConfig{
			Listen: []byte(`"127.0.0.1"`), Port: local, Tag: tag, Protocol: "tunnel", Settings: settings,
		})
		rule, _ := json.Marshal(map[string]any{"type": "field", "inboundTag": []string{tag}, "outboundTag": parent})
		r.rules = append(r.rules, rule)
		peer.Endpoint = net.JoinHostPort("127.0.0.1", strconv.Itoa(local))
	}
	return nil
}

func (r *awgPeerRoutes) install() error {
	routing := make(map[string]json.RawMessage)
	if len(r.cfg.RouterConfig) != 0 && !bytes.Equal(bytes.TrimSpace(r.cfg.RouterConfig), []byte("null")) {
		if err := json.Unmarshal(r.cfg.RouterConfig, &routing); err != nil {
			return err
		}
	}
	var existing []json.RawMessage
	if routes := routing["rules"]; len(routes) != 0 {
		if err := json.Unmarshal(routes, &existing); err != nil {
			return err
		}
	}
	var script string
	_ = json.Unmarshal(routing["script"], &script)
	if script != "" && len(existing) == 0 && routing["domainStrategy"] == nil {
		return errors.New("AmneziaWG outbound chains require rule-based routing")
	}
	rules, err := json.Marshal(append(r.rules, existing...))
	if err != nil {
		return err
	}
	routing["rules"] = rules
	r.cfg.RouterConfig, err = json.Marshal(routing)
	return err
}

// The local SOCKS leg reaches the panel's embedded device. Only its peer
// transport takes the configured parent.
func stripAWGPeerParent(raw json.RawMessage) ([]byte, error) {
	var ob map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&ob); err != nil {
		return nil, err
	}
	stream, _ := ob["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	delete(sockopt, "dialerProxy")
	return json.Marshal(ob)
}
