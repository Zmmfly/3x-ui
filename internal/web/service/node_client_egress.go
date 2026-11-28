package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/google/uuid"

	"gorm.io/gorm/clause"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgkern"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/util/json_util"
	"github.com/mhsanaei/3x-ui/v3/internal/web/runtime"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

var relayState struct {
	sync.Mutex
	port    int
	brokers map[string]*nodeegress.Broker
}

var policyWriteMu sync.Mutex

// A zero digest marks a committed policy whose runtime update still needs a retry.
// All access is serialized by policyWriteMu.
var installedPolicies = make(map[string][32]byte)

const masterRelayTag = "xui-master-client-egress"

func masterRelayPort() (int, error) {
	relayState.Lock()
	defer relayState.Unlock()
	if relayState.port == 0 {
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		relayState.port = l.Addr().(*net.TCPAddr).Port
		if err := l.Close(); err != nil {
			return 0, err
		}
	}
	return relayState.port, nil
}

func brokerPort(channel string) (int, error) {
	relayState.Lock()
	defer relayState.Unlock()
	if relayState.brokers == nil {
		relayState.brokers = make(map[string]*nodeegress.Broker)
	}
	if b := relayState.brokers[channel]; b != nil {
		return b.Port(), nil
	}
	b, err := nodeegress.NewBroker()
	if err != nil {
		return 0, err
	}
	relayState.brokers[channel] = b
	return b.Port(), nil
}

func StopNodeClientEgress() {
	relayState.Lock()
	defer relayState.Unlock()
	for name, b := range relayState.brokers {
		b.Close()
		delete(relayState.brokers, name)
	}
}

// SaveNodeClientEgress applies the guard route before acknowledging the policy.
// Thus the following client/inbound RPC cannot start accepting new traffic via
// a same-named local exit while its master's route is still pending.
func SaveNodeClientEgress(policy nodeegress.Policy) error {
	return saveNodeClientEgress(policy, applyNodeClientEgress)
}

func saveNodeClientEgress(policy nodeegress.Policy, apply func() error) error {
	if !policy.Valid() {
		return errors.New("invalid node client egress policy")
	}
	policyWriteMu.Lock()
	defer policyWriteMu.Unlock()
	db := database.GetDB()
	var saved model.NodeClientEgress
	err := db.Where("channel = ?", policy.Channel).Limit(1).Find(&saved).Error
	if err != nil {
		return err
	}
	installed, seen := installedPolicies[policy.Channel]
	if len(policy.Routes) == 0 && saved.Channel == "" && !seen {
		return nil
	}
	raw, err := json.Marshal(policy.Routes)
	if err != nil {
		return err
	}
	if len(policy.Routes) == 0 {
		if saved.Channel != "" {
			if err := db.Delete(&saved).Error; err != nil {
				return err
			}
		}
		relayState.Lock()
		if b := relayState.brokers[policy.Channel]; b != nil {
			b.Close()
			delete(relayState.brokers, policy.Channel)
		}
		relayState.Unlock()
	} else if string(raw) != saved.Routes {
		if err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "channel"}}, DoUpdates: clause.AssignmentColumns([]string{"routes"})}).Create(&model.NodeClientEgress{Channel: policy.Channel, Routes: string(raw)}).Error; err != nil {
			return err
		}
	} else if installed == sha256.Sum256(raw) {
		return nil
	}
	installedPolicies[policy.Channel] = [32]byte{}
	if err := apply(); err != nil {
		return err
	}
	if len(policy.Routes) == 0 {
		delete(installedPolicies, policy.Channel)
	} else {
		installedPolicies[policy.Channel] = sha256.Sum256(raw)
	}
	return nil
}

func applyNodeClientEgress() error {
	if err := amneziawgkern.GetManager().ReconcileRunningEgress(); err != nil {
		return err
	}
	if err := (&InboundService{}).ReconcileRunningMtprotoEgress(); err != nil {
		return err
	}
	x := &XrayService{}
	if x.IsXrayRunning() {
		if err := x.RestartXray(false); err != nil {
			x.SetToNeedReconcile()
			return err
		}
	} else {
		x.SetToNeedReconcile()
	}
	return nil
}

func ServeNodeClientEgress(w http.ResponseWriter, r *http.Request) {
	relayState.Lock()
	b := relayState.brokers[r.Header.Get("X-3x-Egress-Channel")]
	relayState.Unlock()
	if b == nil {
		http.NotFound(w, r)
		return
	}
	b.ServeHTTP(w, r)
}

type masterAssignment struct {
	nodeegress.Route
	target string
}

func relayCredential(key []byte, parts ...string) string {
	h := hmac.New(sha256.New, key)
	// JSON length-delimits every component including untrusted usernames and tags.
	_ = json.NewEncoder(h).Encode(parts)
	var id uuid.UUID
	copy(id[:], h.Sum(nil))
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id.String()
}

// Compute only from the master's canonical memberships, independent of how a
// satellite names its own outbounds. The effective assignment changes at the
// master, so an old satellite credential can never keep an old destination.
func (s *SettingService) nodeAssignments(nodeID int) (string, []masterAssignment, error) {
	db := database.GetDB()
	def, err := s.GetDefaultOutboundTag()
	if err != nil {
		return "", nil, err
	}
	var rows []struct {
		Tag         string
		Email       *string
		OutboundTag *string
	}
	q := db.Table("inbounds i").Select("i.tag, c.email, c.outbound_tag").
		Joins("LEFT JOIN client_inbounds ci ON ci.inbound_id=i.id LEFT JOIN clients c ON c.id=ci.client_id").
		Where("i.node_id = ? AND i.enable = ? AND i.tag <> ''", nodeID, true)
	if def == "" {
		q = q.Where("c.outbound_tag <> ''")
	}
	if err := q.Order("i.tag,c.email").Scan(&rows).Error; err != nil {
		return "", nil, err
	}
	key, err := s.GetSecret()
	if err != nil {
		return "", nil, err
	}
	channel := relayCredential(key, "node-client-egress-channel", strconv.Itoa(nodeID))
	var result []masterAssignment
	add := func(inbound, email, target string) {
		result = append(result, masterAssignment{Route: nodeegress.Route{
			Inbound: inbound, User: email, ID: relayCredential(key, "node-client-egress-user", channel, inbound, email),
		}, target: target})
	}
	previous := ""
	for _, r := range rows {
		if r.Tag != previous && def != "" {
			add(r.Tag, "", def)
		}
		previous = r.Tag
		if r.Email == nil || *r.Email == "" {
			continue
		}
		target := def
		if r.OutboundTag != nil && *r.OutboundTag != "" {
			target = *r.OutboundTag
		}
		if target != "" {
			add(r.Tag, *r.Email, target)
		}
	}
	return channel, result, nil
}

func (s *SettingService) SyncNodeClientEgress(ctx context.Context, rt *runtime.Remote, node *model.Node) error {
	return rt.SyncCurrentClientEgress(ctx, func() (nodeegress.Policy, int, error) {
		channel, desired, err := s.nodeAssignments(node.Id)
		if err != nil {
			return nodeegress.Policy{}, 0, err
		}
		p := nodeegress.Policy{Channel: channel}
		port := 0
		if len(desired) > 0 {
			port, err = masterRelayPort()
			if err != nil {
				return nodeegress.Policy{}, 0, err
			}
			for _, a := range desired {
				a.Inbound = rt.SatelliteTag(a.Inbound)
				p.Routes = append(p.Routes, a.Route)
			}
		}
		if err := syncMasterEgress(node.Id, desired); err != nil {
			return nodeegress.Policy{}, 0, err
		}
		return p, port, nil
	})
}

func relayAlias(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%s-%x", masterRelayTag, sum[:16])
}

func collectNodeClientEgress(cfg *xray.Config) ([]clientEgressRoute, error) {
	db := database.GetDB()
	var policies []model.NodeClientEgress
	if err := db.Order("channel").Find(&policies).Error; err != nil {
		return nil, err
	}
	var ausers []map[string]any
	var generated []map[string]any
	var masterRoutes, clientRoutes, defaultRoutes []clientEgressRoute
	occupied := map[[2]string]bool{}
	for _, saved := range policies {
		var routes []nodeegress.Route
		if err := json.Unmarshal([]byte(saved.Routes), &routes); err != nil {
			return nil, err
		}
		p := nodeegress.Policy{Channel: saved.Channel, Routes: routes}
		if !p.Valid() {
			return nil, errors.New("invalid stored master egress policy")
		}
		port, err := brokerPort(p.Channel)
		if err != nil {
			return nil, err
		}
		for _, r := range p.Routes {
			key := [2]string{r.Inbound, r.User}
			if occupied[key] {
				return nil, fmt.Errorf("multiple masters claim the same client egress on %q", r.Inbound)
			}
			occupied[key] = true
			alias := relayAlias(r.ID)
			generated = append(generated, map[string]any{"tag": alias, "protocol": "vless", "settings": map[string]any{"address": "127.0.0.1", "port": port, "id": r.ID, "encryption": "none"}})
			cr := clientEgressRoute{inbound: r.Inbound, tag: alias}
			if r.User == "" {
				defaultRoutes = append(defaultRoutes, cr)
			} else {
				cr.users = []string{r.User}
				clientRoutes = append(clientRoutes, cr)
			}
		}
	}

	// Each node's relay login is scoped to a single listener, identity and
	// selected exit. Use an internal stats identity: the actual user has already
	// been metered on the satellite and its traffic sync is authoritative.
	var ids []int
	if err := db.Model(&model.Node{}).Where("enable = ?", true).Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	for _, id := range ids {
		_, assignments, err := (&SettingService{}).nodeAssignments(id)
		if err != nil {
			return nil, err
		}
		for _, a := range assignments {
			email := relayAlias(a.ID)
			ausers = append(ausers, map[string]any{"id": a.ID, "email": email})
			masterRoutes = append(masterRoutes, clientEgressRoute{inbound: masterRelayTag, tag: a.target, users: []string{email}})
		}
	}
	if len(generated) > 0 {
		var outbounds []json.RawMessage
		if len(cfg.OutboundConfigs) > 0 {
			if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
				return nil, err
			}
		}
		tags := map[string]bool{}
		for _, raw := range outbounds {
			var o struct{ Tag string }
			if err := json.Unmarshal(raw, &o); err != nil {
				return nil, err
			}
			tags[o.Tag] = true
		}
		if err := protectMasterRelaySelectors(cfg, existingPoolSelectorTags(cfg, tags)); err != nil {
			return nil, err
		}
		for _, o := range generated {
			tag := o["tag"].(string)
			if tags[tag] {
				return nil, fmt.Errorf("master egress conflicts with outbound tag %q", tag)
			}
			tags[tag] = true
			raw, err := json.Marshal(o)
			if err != nil {
				return nil, err
			}
			outbounds = append(outbounds, raw)
		}
		raw, err := json.Marshal(outbounds)
		if err != nil {
			return nil, err
		}
		cfg.OutboundConfigs = raw
	}
	if len(ausers) > 0 {
		if slices.ContainsFunc(cfg.InboundConfigs, func(ib xray.InboundConfig) bool { return ib.Tag == masterRelayTag }) {
			return nil, fmt.Errorf("inbound tag %q is reserved while serving managed egress", masterRelayTag)
		}
		port, err := masterRelayPort()
		if err != nil {
			return nil, err
		}
		// The satellite already owns quota, online state and per-user traffic.
		level, err := sidecarRelayPolicyLevel(cfg)
		if err != nil {
			return nil, err
		}
		for _, account := range ausers {
			account["level"] = level
		}
		raw, err := json.Marshal(map[string]any{"decryption": "none", "clients": ausers})
		if err != nil {
			return nil, err
		}
		cfg.InboundConfigs = append(cfg.InboundConfigs, xray.InboundConfig{Listen: []byte(`"127.0.0.1"`), Port: port, Tag: masterRelayTag, Protocol: "vless", Settings: raw})
	}
	return append(append(masterRoutes, clientRoutes...), defaultRoutes...), nil
}

var masterPolicies struct {
	sync.Mutex
	digests map[int][32]byte
}

func syncMasterEgress(id int, assignments []masterAssignment) error {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, a := range assignments {
		_ = enc.Encode([2]string{a.ID, a.target})
	}
	digest := [32]byte(h.Sum(nil))
	masterPolicies.Lock()
	defer masterPolicies.Unlock()
	previous, ok := masterPolicies.digests[id]
	if (!ok && len(assignments) == 0) || previous == digest {
		return nil
	}
	x := &XrayService{}
	if x.IsXrayRunning() {
		if err := x.RestartXray(false); err != nil {
			x.SetToNeedReconcile()
			return err
		}
	} else {
		x.SetToNeedReconcile()
	}
	if len(assignments) == 0 {
		delete(masterPolicies.digests, id)
		return nil
	}
	if masterPolicies.digests == nil {
		masterPolicies.digests = make(map[int][32]byte)
	}
	masterPolicies.digests[id] = digest
	return nil
}

func protectMasterRelaySelectors(cfg *xray.Config, originalTags []string) error {
	prefix := masterRelayTag + "-"
	var router map[string]any
	if err := readPoolConfig(cfg.RouterConfig, &router); err != nil {
		return err
	}
	changed := false
	if balancers, ok := router["balancers"].([]any); ok {
		for _, item := range balancers {
			if b, ok := item.(map[string]any); ok {
				modified, err := protectGeneratedSelector(b, "selector", originalTags, prefix, "")
				if err != nil {
					return err
				}
				changed = changed || modified
			}
		}
	}
	if changed {
		raw, err := json.Marshal(router)
		if err != nil {
			return err
		}
		cfg.RouterConfig = raw
	}
	for _, section := range []*json_util.RawMessage{&cfg.Observatory, &cfg.BurstObservatory} {
		var doc map[string]any
		if err := readPoolConfig(*section, &doc); err != nil {
			return err
		}
		modified, err := protectGeneratedSelector(doc, "subjectSelector", originalTags, prefix, "")
		if err != nil {
			return err
		}
		if modified {
			raw, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			*section = raw
		}
	}
	return nil
}
