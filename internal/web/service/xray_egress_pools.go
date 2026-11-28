package service

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Each block is one selector. A live balancer selects only the blocks installed
// by that routing generation, even while the hot apply adds the next block.
const (
	poolTicketBlock    = 8
	poolInternalPrefix = "_xui-egress-pool-"
	poolDenyTag        = poolInternalPrefix + "unavailable"
	poolBridgeTag      = poolInternalPrefix + "handoff"
)

func poolMemberRulePrefix(id int) string {
	return poolInternalPrefix + strconv.Itoa(id) + "-member-"
}

func poolTicketCount(members int) int {
	return ((2*members + poolTicketBlock - 1) / poolTicketBlock) * poolTicketBlock
}

// PoolMemberWeights returns the actual round-robin ticket count for each member.
// Availability gates eligibility. Stability and latency (including jitter) measure
// quality; each additional MiB/s of recent traffic increases the load penalty.
// Every reachable member keeps one ticket; the remaining tickets are allocated
// proportionally by largest remainder so whole tickets sum to the exact budget.
func PoolMemberWeights(pool model.OutboundPool, health map[string]model.OutboundHealth) map[string]int {
	type share struct {
		tag       string
		score     float64
		remainder float64
	}
	weights := make(map[string]int)
	var shares []share
	var total float64
	for _, tag := range pool.Members {
		h, ok := health[tag]
		if !ok || !h.Healthy || h.CheckedAt <= 0 || weights[tag] != 0 {
			continue
		}
		score := (0.01 + 0.99*min(1, max(0, h.Stability))) /
			(1 + float64(max(0, h.DelayMs)) + max(0, h.JitterMs)) /
			(1 + max(0, h.LoadBps)/(1<<20))
		if !(score > 0) || math.IsInf(score, 0) {
			continue
		}
		weights[tag] = 1
		shares = append(shares, share{tag: tag, score: score})
		total += score
	}
	if len(shares) == 0 {
		return weights
	}
	budget := poolTicketCount(len(shares))
	extra := budget - len(shares)
	left := extra
	for i := range shares {
		s := &shares[i]
		ideal := s.score / total * float64(extra)
		whole := int(ideal)
		weights[s.tag] += whole
		s.remainder = ideal - float64(whole)
		left -= whole
	}
	sort.Slice(shares, func(i, j int) bool {
		if shares[i].remainder == shares[j].remainder {
			return shares[i].tag < shares[j].tag
		}
		return shares[i].remainder > shares[j].remainder
	})
	for _, s := range shares[:left] {
		weights[s.tag]++
	}
	return weights
}

// Spread each member's tickets through the cycle, including at low request
// rates. Xray's roundRobin enumerates handlers in lexicographic tag order.
func poolTicketTargets(weights map[string]int) []string {
	type ticket struct {
		tag      string
		position float64
	}
	var tickets []ticket
	for tag, weight := range weights {
		for i := range weight {
			tickets = append(tickets, ticket{tag, (float64(i) + 0.5) / float64(weight)})
		}
	}
	sort.Slice(tickets, func(i, j int) bool {
		if tickets[i].position == tickets[j].position {
			return tickets[i].tag < tickets[j].tag
		}
		return tickets[i].position < tickets[j].position
	})
	targets := make([]string, len(tickets))
	for i, t := range tickets {
		targets[i] = t.tag
	}
	if len(targets) == 0 {
		// Keep the first block across routing reloads. If the core dispatches
		// through a balancer with no candidate, it tries its default outbound.
		for range poolTicketBlock {
			targets = append(targets, poolDenyTag)
		}
	}
	return targets
}

func readPoolConfig(raw []byte, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}

// Each SOCKS handoff creates a fresh dispatch context. Internal accounts have
// no user meters, and access records retain the route assigned to each hop.
type poolHandoff struct {
	port   int
	secret []byte
}

func (b poolHandoff) password(user string) string {
	mac := hmac.New(sha256.New, b.secret)
	mac.Write([]byte("3x-ui/egress-pool/handoff/v1/" + user))
	return hex.EncodeToString(mac.Sum(nil))
}

func (b poolHandoff) outbound(tag, user, pass string) map[string]any {
	return map[string]any{"tag": tag, "protocol": "socks", "settings": map[string]any{
		"address": "127.0.0.1", "port": b.port, "user": user, "pass": pass,
	}}
}

// Xray enables SO_REUSEPORT on TCP listeners. Hold the matching UDP port
// exclusively so concurrently starting panels cannot share a TCP handoff.
var poolHandoffLease struct {
	sync.Mutex
	socket *net.UDPConn
}

func poolHandoffReserves(port int) bool {
	poolHandoffLease.Lock()
	defer poolHandoffLease.Unlock()
	socket := poolHandoffLease.socket
	return socket != nil && socket.LocalAddr().(*net.UDPAddr).Port == port
}

func releasePoolHandoffPort() {
	poolHandoffLease.Lock()
	defer poolHandoffLease.Unlock()
	setPoolHandoffLease(nil)
}

// Caller holds the lease lock.
func setPoolHandoffLease(socket *net.UDPConn) {
	if poolHandoffLease.socket != nil {
		_ = poolHandoffLease.socket.Close()
	}
	poolHandoffLease.socket = socket
}

func poolHandoffPort(cfg *xray.Config, inbounds []*model.Inbound) (int, error) {
	used := make(map[int]bool, len(cfg.InboundConfigs))
	for _, inbound := range cfg.InboundConfigs {
		used[inbound.Port] = true
	}
	// Native sidecars bind their own public ports outside the core config.
	for _, inbound := range inbounds {
		if !inbound.Enable || inbound.NodeID != nil {
			continue
		}
		used[inbound.Port] = true
		if inbound.MtprotoClientEgressPort != nil {
			used[*inbound.MtprotoClientEgressPort] = true
		}
		if inbound.Protocol == model.MTProto {
			used[parseRouteXrayPort(inbound.Settings)] = true
		}
	}

	poolHandoffLease.Lock()
	defer poolHandoffLease.Unlock()
	current := 0
	if socket := poolHandoffLease.socket; socket != nil {
		current = socket.LocalAddr().(*net.UDPAddr).Port
		if used[current] {
			setPoolHandoffLease(nil)
			current = 0
		}
	}
	ip := net.IPv4(127, 0, 0, 1)
	if proc := currentXrayProcess(); proc != nil && proc.IsRunning() && proc.GetConfig() != nil {
		for _, inbound := range proc.GetConfig().InboundConfigs {
			if inbound.Tag != poolBridgeTag || used[inbound.Port] {
				continue
			}
			if current == inbound.Port {
				return current, nil
			}
			// Adopt an already-running core's bridge when its port is still ours.
			if socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: inbound.Port}); err == nil {
				setPoolHandoffLease(socket)
				return inbound.Port, nil
			}
		}
	}
	tcpAvailable := func(port int) bool {
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip, Port: port})
		if err != nil {
			return false
		}
		_ = l.Close()
		return true
	}
	if current != 0 && tcpAvailable(current) {
		return current, nil
	}
	for range 17 {
		socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
		if err != nil {
			return 0, err
		}
		port := socket.LocalAddr().(*net.UDPAddr).Port
		if !used[port] && tcpAvailable(port) {
			setPoolHandoffLease(socket)
			return port, nil
		}
		_ = socket.Close()
	}
	return 0, errors.New("could not allocate a loopback port for the outbound pool handoff")
}

func liveEgressPool(p model.OutboundPool) bool {
	return !p.DeletedAt.Valid && len(p.Members) > 0
}

func applyStoredEgressPools(cfg *xray.Config, members map[string][]string, inbounds []*model.Inbound) error {
	svc := &EgressPoolService{}
	pools, err := svc.RuntimePools()
	if err != nil {
		return err
	}
	live := slices.ContainsFunc(pools, liveEgressPool)
	if !live {
		releasePoolHandoffPort()
	}
	if len(pools) == 0 {
		return nil
	}
	if members != nil {
		for _, pool := range pools {
			members[pool.Tag] = pool.Members
		}
	}
	var bridge poolHandoff
	var health map[string]model.OutboundHealth
	if live {
		health, err = svc.Health()
		if err != nil {
			return err
		}
		bridge.secret, err = (&SettingService{}).GetSecret()
		if err != nil {
			return err
		}
		bridge.port, err = poolHandoffPort(cfg, inbounds)
		if err != nil {
			return err
		}
	}
	return injectEgressPools(cfg, pools, health, bridge)
}

func injectEgressPools(cfg *xray.Config, pools []model.OutboundPool, health map[string]model.OutboundHealth, bridge poolHandoff) error {
	if len(pools) == 0 {
		return nil
	}
	var outbounds []map[string]any
	if err := readPoolConfig(cfg.OutboundConfigs, &outbounds); err != nil {
		return fmt.Errorf("outbound pools: read outbounds: %w", err)
	}
	var routing map[string]any
	if err := readPoolConfig(cfg.RouterConfig, &routing); err != nil {
		return fmt.Errorf("outbound pools: read routing: %w", err)
	}
	if routing == nil {
		routing = make(map[string]any)
	}

	outboundTags := make(map[string]bool, len(outbounds))
	for _, ob := range outbounds {
		tag, _ := ob["tag"].(string)
		outboundTags[tag] = true
	}
	balancers, ok := routing["balancers"].([]any)
	if !ok && routing["balancers"] != nil {
		return errors.New("outbound pools: routing.balancers must be an array")
	}
	rules, ok := routing["rules"].([]any)
	if !ok && routing["rules"] != nil {
		return errors.New("outbound pools: routing.rules must be an array")
	}
	live := slices.ContainsFunc(pools, liveEgressPool)
	used := make(map[string]bool)
	for tag := range outboundTags {
		used[tag] = true
	}
	for _, inbound := range cfg.InboundConfigs {
		if live && strings.HasPrefix(inbound.Tag, poolInternalPrefix) {
			return fmt.Errorf("inbound tag %q conflicts with the internal outbound pool namespace", inbound.Tag)
		}
	}
	for _, raw := range rules {
		r, _ := raw.(map[string]any)
		tag, _ := r["ruleTag"].(string)
		if live && strings.HasPrefix(tag, poolInternalPrefix) {
			return fmt.Errorf("routing rule %q conflicts with the internal outbound pool namespace", tag)
		}
	}
	for _, raw := range balancers {
		b, _ := raw.(map[string]any)
		tag, _ := b["tag"].(string)
		used[tag] = true
	}
	for tag := range used {
		if live && strings.HasPrefix(tag, poolInternalPrefix) {
			return fmt.Errorf("tag %q conflicts with the internal outbound pool namespace", tag)
		}
	}
	deny := func(tag string) map[string]any {
		return map[string]any{"tag": tag, "protocol": "blackhole", "settings": map[string]any{}}
	}
	// With no template outbound, unmatched traffic had no usable default.
	if live && len(outbounds) == 0 {
		outbounds = append(outbounds, deny(poolDenyTag))
	}
	originalBalancerCount := len(balancers)
	var poolRules []any
	var accounts []map[string]string
	addAccount := func(user string) string {
		pass := bridge.password(user)
		accounts = append(accounts, map[string]string{"user": user, "pass": pass})
		return pass
	}
	for _, pool := range pools {
		public := model.OutboundPoolTag(pool.Id)
		if pool.Id <= 0 || used[public] {
			return fmt.Errorf("outbound pool tag %q is invalid or already in use", public)
		}
		used[public] = true
		if !liveEgressPool(pool) {
			outbounds = append(outbounds, deny(public))
			continue
		}
		// The SOCKS account list is static in Xray. Reserve all potential
		// ticket credentials, so health changes only replace routes/outbounds
		// and leave the listener and other pools' connections in place.
		capacity := poolTicketCount(len(pool.Members))
		// Do not route a stale member or one removed since its last check.
		pool.Members = slices.DeleteFunc(slices.Clone(pool.Members), func(tag string) bool { return !outboundTags[tag] })
		prefix := poolInternalPrefix + strconv.Itoa(pool.Id) + "-"
		user, chooser := prefix+"client", prefix+"balance"
		targets := poolTicketTargets(PoolMemberWeights(pool, health))
		if bridge.port <= 0 || len(bridge.secret) == 0 {
			return errors.New("outbound pool handoff is not configured")
		}
		outbounds = append(outbounds, bridge.outbound(public, user, addAccount(user)))
		slotsByTarget := make(map[string][]string)
		var order, selectors []string
		for slot := range capacity {
			block := fmt.Sprintf("%st%08x-", prefix, slot/poolTicketBlock)
			key := block + strconv.Itoa(slot%poolTicketBlock)
			pass := addAccount(key)
			if slot >= len(targets) {
				continue
			}
			target := targets[slot]
			if slot%poolTicketBlock == 0 {
				selectors = append(selectors, block)
			}
			outbounds = append(outbounds, bridge.outbound(key, key, pass))
			if len(slotsByTarget[target]) == 0 {
				order = append(order, target)
			}
			slotsByTarget[target] = append(slotsByTarget[target], key)
		}
		balancers = append(balancers, map[string]any{
			"tag": chooser, "selector": selectors, "strategy": map[string]any{"type": "roundRobin"},
		})
		poolRules = append(poolRules, map[string]any{"type": "field", "inboundTag": []string{poolBridgeTag}, "user": []string{user}, "balancerTag": chooser})
		for i, target := range order {
			poolRules = append(poolRules, map[string]any{
				"type": "field", "ruleTag": poolMemberRulePrefix(pool.Id) + strconv.Itoa(i),
				"inboundTag": []string{poolBridgeTag}, "user": slotsByTarget[target], "outboundTag": target,
			})
		}
	}
	originalTags := existingPoolSelectorTags(cfg, outboundTags)
	changed := false
	for _, raw := range balancers[:originalBalancerCount] {
		b, _ := raw.(map[string]any)
		ok, err := protectPoolSelector(b, "selector", originalTags, live)
		if err != nil {
			return err
		}
		changed = changed || ok
	}
	observer, err := poolObserver(cfg.Observatory, originalTags, live)
	if err != nil {
		return err
	}
	burst, err := poolObserver(cfg.BurstObservatory, originalTags, live)
	if err != nil {
		return err
	}
	if !live {
		// Empty and retired pools remain explicit reject handlers, including
		// in templates using routing scripts or custom internal-looking tags.
		raw, err := json.Marshal(outbounds)
		if err != nil {
			return err
		}
		router := cfg.RouterConfig
		if changed {
			router, err = json.Marshal(routing)
			if err != nil {
				return err
			}
		}
		cfg.RouterConfig, cfg.OutboundConfigs = router, raw
		cfg.Observatory, cfg.BurstObservatory = observer, burst
		return nil
	}
	if script, _ := routing["script"].(string); script != "" && !routingScriptRefused(routing) {
		return errors.New("outbound pools require rule-based routing: the configured Xray routing script owns route selection")
	}
	if len(outboundTags) > 0 {
		outbounds = append(outbounds, deny(poolDenyTag))
	}
	poolRules = append(poolRules, map[string]any{"type": "field", "inboundTag": []string{poolBridgeTag}, "outboundTag": poolDenyTag})
	routing["rules"] = append(poolRules, rules...)
	routing["balancers"] = balancers
	obs, err := json.Marshal(outbounds)
	if err != nil {
		return err
	}
	router, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	inbound, pol, err := bridge.inboundWithPolicy(cfg.Policy, accounts)
	if err != nil {
		return err
	}
	cfg.InboundConfigs = append(cfg.InboundConfigs, inbound)
	cfg.Policy, cfg.OutboundConfigs, cfg.RouterConfig = pol, obs, router
	cfg.Observatory, cfg.BurstObservatory = observer, burst
	if len(cfg.Stats) == 0 || bytes.Equal(bytes.TrimSpace(cfg.Stats), []byte("null")) {
		cfg.Stats = []byte("{}")
	}
	return nil
}

func (bridge poolHandoff) inboundWithPolicy(rawPolicy []byte, accounts []map[string]string) (xray.InboundConfig, []byte, error) {
	var policy map[string]any
	if err := readPoolConfig(rawPolicy, &policy); err != nil {
		return xray.InboundConfig{}, nil, fmt.Errorf("outbound pools: read policy: %w", err)
	}
	if policy == nil {
		policy = make(map[string]any)
	}
	system, ok := policy["system"].(map[string]any)
	if !ok && policy["system"] != nil {
		return xray.InboundConfig{}, nil, errors.New("outbound pools: policy.system must be an object")
	}
	if system == nil {
		system = make(map[string]any)
	}
	system["statsOutboundUplink"], system["statsOutboundDownlink"] = true, true
	policy["system"] = system
	pol, err := json.Marshal(policy)
	if err != nil {
		return xray.InboundConfig{}, nil, err
	}
	// An unconfigured level uses the core's default (unmetered) user
	// policy, leaving all operator-defined levels untouched.
	level := uint32(math.MaxUint32)
	levels, _ := policy["levels"].(map[string]any)
	for levels[strconv.FormatUint(uint64(level), 10)] != nil {
		level--
	}
	settings, err := json.Marshal(map[string]any{"auth": "password", "accounts": accounts, "udp": true, "ip": "127.0.0.1", "userLevel": level})
	if err != nil {
		return xray.InboundConfig{}, nil, err
	}
	return xray.InboundConfig{Tag: poolBridgeTag, Listen: []byte(`"127.0.0.1"`), Port: bridge.port, Protocol: "socks", Settings: settings}, pol, nil
}
