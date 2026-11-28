package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/websocket"
)

const defaultPoolProbeSeconds = 300

type EgressPoolService struct{}

type EgressPoolNode struct {
	Tag            string `json:"tag" example:"edge-a"`
	Protocol       string `json:"protocol" example:"socks"`
	SubscriptionId int    `json:"subscriptionId" example:"2"`
}

type EgressPoolSubscription struct {
	Id     int    `json:"id" example:"2"`
	Remark string `json:"remark" example:"Provider"`
}

type EgressPoolState struct {
	Pools         []model.OutboundPool            `json:"pools"`
	Policy        model.OutboundPoolPolicy        `json:"policy"`
	Health        map[string]model.OutboundHealth `json:"health"`
	Nodes         []EgressPoolNode                `json:"nodes"`
	Subscriptions []EgressPoolSubscription        `json:"subscriptions"`
}

func poolPolicy(db *gorm.DB) (model.OutboundPoolPolicy, error) {
	var row model.OutboundPoolPolicy
	res := db.Where("id = 1").Limit(1).Find(&row)
	if res.Error != nil {
		return row, res.Error
	}
	if res.RowsAffected == 0 {
		return model.OutboundPoolPolicy{Id: 1, ProbeInterval: defaultPoolProbeSeconds, SubscriptionIds: []int{}}, nil
	}
	return row, nil
}

func (*EgressPoolService) Policy() (model.OutboundPoolPolicy, error) {
	return poolPolicy(database.GetDB())
}

// Lock the same row before changing graph edges in pool and template transactions.
func lockPoolPolicy(tx *gorm.DB) (model.OutboundPoolPolicy, error) {
	defaults := model.OutboundPoolPolicy{Id: 1, ProbeInterval: defaultPoolProbeSeconds, SubscriptionIds: []int{}}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&defaults).Error; err != nil {
		return defaults, err
	}
	return poolPolicy(tx.Clauses(clause.Locking{Strength: "UPDATE"}))
}

func (*EgressPoolService) List() ([]model.OutboundPool, error) {
	return listOutboundPools(database.GetDB())
}

func (*EgressPoolService) RuntimePools() ([]model.OutboundPool, error) {
	return listOutboundPools(database.GetDB().Unscoped())
}

func listOutboundPools(db *gorm.DB) ([]model.OutboundPool, error) {
	var pools []model.OutboundPool
	if err := db.Order("id").Find(&pools).Error; err != nil {
		return nil, err
	}
	for i := range pools {
		pools[i].Tag = model.OutboundPoolTag(pools[i].Id)
		if pools[i].DeletedAt.Valid {
			pools[i].Members = []string{}
		}
	}
	return pools, nil
}

func OutboundPoolChainMembers(tx *gorm.DB) (map[string][]string, error) {
	pools, err := listOutboundPools(tx)
	if err != nil {
		return nil, err
	}
	edges := make(map[string][]string, len(pools))
	for _, pool := range pools {
		edges[pool.Tag] = pool.Members
	}
	return edges, nil
}

type poolTemplateTags struct {
	Outbounds []EgressPoolNode
	Inbounds  []struct{ Tag string }
	Routing   struct {
		Balancers      []struct{ Tag string }
		Script         string
		DomainStrategy any
		Rules          []struct{ RuleTag string }
	}
}

func (t poolTemplateTags) occupiedTags() map[string]bool {
	used := make(map[string]bool)
	for _, inbound := range t.Inbounds {
		if strings.HasPrefix(inbound.Tag, poolInternalPrefix) {
			used[inbound.Tag] = true
		}
	}
	for _, balancer := range t.Routing.Balancers {
		used[balancer.Tag] = true
	}
	for _, out := range t.Outbounds {
		used[out.Tag] = true
	}
	for _, rule := range t.Routing.Rules {
		if strings.HasPrefix(rule.RuleTag, poolInternalPrefix) {
			used[rule.RuleTag] = true
		}
	}
	return used
}

func poolInventory() ([]EgressPoolNode, poolTemplateTags, error) {
	template, err := (&SettingService{}).GetXrayConfigTemplate()
	if err != nil {
		return nil, poolTemplateTags{}, err
	}
	var cfg poolTemplateTags
	if err := json.Unmarshal([]byte(template), &cfg); err != nil {
		return nil, poolTemplateTags{}, err
	}
	sources := make(map[string]int)
	prepend, after, err := (&OutboundSubscriptionService{}).activeOutboundsWithSources(sources)
	if err != nil {
		return nil, poolTemplateTags{}, err
	}
	for _, value := range append(prepend, after...) {
		ob, _ := value.(map[string]any)
		tag, _ := ob["tag"].(string)
		protocol, _ := ob["protocol"].(string)
		cfg.Outbounds = append(cfg.Outbounds, EgressPoolNode{Tag: tag, Protocol: protocol, SubscriptionId: sources[tag]})
	}
	nodes := make([]EgressPoolNode, 0, len(cfg.Outbounds))
	seen := make(map[string]bool, len(cfg.Outbounds))
	for _, node := range cfg.Outbounds {
		if node.Tag == "" || seen[node.Tag] {
			continue
		}
		seen[node.Tag] = true
		switch strings.ToLower(node.Protocol) {
		case "", "freedom", "dns", "blackhole", "loopback":
			continue
		}
		if node.Tag != "blocked" {
			nodes = append(nodes, node)
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Tag < nodes[j].Tag })
	return nodes, cfg, nil
}

func (*EgressPoolService) Nodes() ([]EgressPoolNode, error) {
	nodes, _, err := poolInventory()
	return nodes, err
}

func poolHealth(db *gorm.DB) (map[string]model.OutboundHealth, error) {
	var rows []model.OutboundHealth
	if err := db.Find(&rows).Error; err != nil {
		return nil, err
	}
	status := make(map[string]model.OutboundHealth, len(rows))
	for _, row := range rows {
		status[row.Tag] = row
	}
	return status, nil
}

func (*EgressPoolService) Health() (map[string]model.OutboundHealth, error) {
	return poolHealth(database.GetDB())
}

func (s *EgressPoolService) State() (*EgressPoolState, error) {
	var state EgressPoolState
	var err error
	if state.Nodes, err = s.Nodes(); err != nil {
		return nil, err
	}
	if state.Policy, err = s.Policy(); err != nil {
		return nil, err
	}
	if state.Health, err = s.Health(); err != nil {
		return nil, err
	}
	if state.Pools, err = s.List(); err != nil {
		return nil, err
	}
	for i, p := range state.Pools {
		state.Pools[i].Weights = PoolMemberWeights(p, state.Health)
	}
	err = database.GetDB().Model(&model.OutboundSubscription{}).Select("id, remark").Order("priority, id").Find(&state.Subscriptions).Error
	return &state, err
}

func insertPool(tx *gorm.DB, pool model.OutboundPool, occupied map[string]bool) (*model.OutboundPool, error) {
	// The inventory was collected before acquiring the policy row lock. An
	// operator may have saved a template with a pool-like tag in the meantime.
	var stored model.Setting
	if err := tx.Select("value").Where("key = ?", "xrayTemplateConfig").Find(&stored).Error; err != nil {
		return nil, err
	}
	if needsPoolTagValidation(stored.Value) {
		var current poolTemplateTags
		if err := json.Unmarshal([]byte(stored.Value), &current); err != nil {
			return nil, err
		}
		for tag := range current.occupiedTags() {
			if strings.HasPrefix(tag, poolInternalPrefix) {
				return nil, fmt.Errorf("tag %q conflicts with the internal outbound pool namespace", tag)
			}
			occupied[tag] = true
		}
	}
	for {
		pool.Id = 0
		if err := tx.Create(&pool).Error; err != nil {
			return nil, err
		}
		pool.Tag = model.OutboundPoolTag(pool.Id)
		if !occupied[pool.Tag] {
			return &pool, nil
		}
		if err := tx.Unscoped().Delete(&pool).Error; err != nil {
			return nil, err
		}
	}
}

func (*EgressPoolService) Save(id int, name string, members []string) (*model.OutboundPool, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 256 {
		return nil, errors.New("pool name must contain 1 to 256 bytes")
	}
	nodes, cfg, err := poolInventory()
	if err != nil {
		return nil, err
	}
	occupied, err := poolActivationTags(cfg)
	if err != nil {
		return nil, err
	}
	available := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		available[node.Tag] = true
	}
	members = slices.Clone(members)
	slices.Sort(members)
	members = slices.Compact(members)
	if len(members) == 0 {
		return nil, errors.New("select at least one outbound")
	}
	for _, tag := range members {
		if !available[tag] {
			return nil, fmt.Errorf("outbound %q is unavailable or cannot be probed", tag)
		}
	}
	var saved *model.OutboundPool
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		if _, err := lockPoolPolicy(tx); err != nil {
			return err
		}
		pool := model.OutboundPool{Name: name, Members: members}
		if id == 0 {
			var err error
			saved, err = insertPool(tx, pool, occupied)
			if err != nil {
				return err
			}
		} else {
			res := tx.Model(&model.OutboundPool{}).Where("id = ? AND region IS NULL", id).Select("Name", "Members").Updates(&pool)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errors.New("manual outbound pool not found")
			}
			pool.Id, pool.Tag = id, model.OutboundPoolTag(id)
			saved = &pool
		}
		edges, err := OutboundPoolChainMembers(tx)
		if err != nil {
			return err
		}
		return ValidateOutboundPoolChainMembers(tx, edges)
	})
	if err != nil {
		return nil, err
	}
	(&XrayService{}).SetToNeedReconcile()
	websocket.BroadcastInvalidate(websocket.MessageTypeOutboundPools)
	return saved, nil
}

func (*EgressPoolService) Delete(id int) error {
	res := database.GetDB().Where("region IS NULL").Delete(&model.OutboundPool{}, id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("manual outbound pool not found")
	}
	(&XrayService{}).SetToNeedReconcile()
	websocket.BroadcastInvalidate(websocket.MessageTypeOutboundPools)
	return nil
}

func (s *EgressPoolService) SetPolicy(policy model.OutboundPoolPolicy) (model.OutboundPoolPolicy, error) {
	if policy.ProbeInterval < 5 || int64(policy.ProbeInterval) > math.MaxInt64/int64(time.Second) {
		return policy, errors.New("probe interval must be at least 5 seconds and fit a duration")
	}
	slices.Sort(policy.SubscriptionIds)
	policy.SubscriptionIds = slices.Compact(policy.SubscriptionIds)
	if policy.SubscriptionIds == nil {
		policy.SubscriptionIds = []int{}
	}
	policy.Id = 1
	nodes, cfg, err := poolInventory()
	if err != nil {
		return policy, err
	}
	occupied := cfg.occupiedTags()
	if policy.AutoRegion {
		if occupied, err = poolActivationTags(cfg); err != nil {
			return policy, err
		}
	}
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		if len(policy.SubscriptionIds) != 0 {
			var count int64
			if err := tx.Model(&model.OutboundSubscription{}).Where("id IN ?", policy.SubscriptionIds).Count(&count).Error; err != nil {
				return err
			}
			if int64(len(policy.SubscriptionIds)) != count {
				return errors.New("unknown outbound subscription")
			}
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&policy).Error; err != nil {
			return err
		}
		health, err := poolHealth(tx)
		if err != nil {
			return err
		}
		_, err = syncPoolRegions(tx, policy, nodes, occupied, health)
		return err
	})
	if err == nil {
		(&XrayService{}).SetToNeedReconcile()
		websocket.BroadcastInvalidate(websocket.MessageTypeOutboundPools)
	}
	return policy, err
}

func (s *EgressPoolService) ProbeTags() ([]string, error) {
	policy, err := s.Policy()
	if err != nil {
		return nil, err
	}
	pools, err := s.List()
	if err != nil || (!policy.AutoRegion && len(pools) == 0) {
		return nil, err
	}
	requested := make(map[string]bool)
	for _, p := range pools {
		if p.Region == nil {
			for _, tag := range p.Members {
				requested[tag] = true
			}
		}
	}
	nodes, err := s.Nodes()
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, node := range nodes {
		if requested[node.Tag] || autoRegionIncludes(policy, node.SubscriptionId) {
			tags = append(tags, node.Tag)
		}
	}
	return tags, nil
}

func autoRegionIncludes(policy model.OutboundPoolPolicy, subscriptionID int) bool {
	return policy.AutoRegion && (len(policy.SubscriptionIds) == 0 || slices.Contains(policy.SubscriptionIds, subscriptionID))
}

func syncPoolRegions(tx *gorm.DB, policy model.OutboundPoolPolicy, nodes []EgressPoolNode, occupied map[string]bool, health map[string]model.OutboundHealth) (bool, error) {
	members := make(map[string][]string)
	for _, node := range nodes {
		h := health[node.Tag]
		if !autoRegionIncludes(policy, node.SubscriptionId) || !hasPoolRegion(h) {
			continue
		}
		members[h.Country] = append(members[h.Country], node.Tag)
	}
	pools, err := listOutboundPools(tx)
	if err != nil {
		return false, err
	}
	edges := make(map[string][]string, len(pools))
	countries := make(map[string]model.OutboundPool)
	for _, pool := range pools {
		if pool.Region == nil {
			edges[pool.Tag] = pool.Members
		} else {
			countries[*pool.Region] = pool
		}
	}
	changed := false
	for _, region := range slices.Sorted(maps.Keys(members)) {
		if _, exists := countries[region]; exists {
			continue
		}
		pool, err := insertPool(tx, model.OutboundPool{Name: region, Region: &region, Members: []string{}}, occupied)
		if err != nil {
			return false, err
		}
		countries[region] = *pool
		changed = true
	}
	regionalTags := make(map[string]bool, len(countries))
	for region, pool := range countries {
		edges[pool.Tag] = members[region]
		regionalTags[pool.Tag] = true
	}
	if err := PruneRegionalPoolCycles(tx, edges, regionalTags); err != nil {
		return false, err
	}
	for _, pool := range countries {
		if desired := edges[pool.Tag]; !slices.Equal(desired, pool.Members) {
			pool.Members = append([]string{}, desired...)
			if err := tx.Model(&pool).Select("Members").Updates(&pool).Error; err != nil {
				return false, err
			}
			changed = true
		}
	}
	return changed, nil
}

func hasPoolRegion(h model.OutboundHealth) bool {
	if len(h.Country) != 2 || h.Country[0] < 'A' || h.Country[0] > 'Z' || h.Country[1] < 'A' || h.Country[1] > 'Z' {
		return false
	}
	a, err := netip.ParseAddr(h.IPv4)
	if err == nil && a.Is4() {
		return true
	}
	a, err = netip.ParseAddr(h.IPv6)
	return err == nil && a.Is6() && !a.Is4In6()
}

func (s *EgressPoolService) ApplyHealth(observations []model.OutboundHealth) error {
	nodes, cfg, err := poolInventory()
	if err != nil {
		return err
	}
	occupied := cfg.occupiedTags()
	available := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		available[node.Tag] = true
	}
	weightsChanged := false
	regionsChanged := false
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		policy, err := lockPoolPolicy(tx)
		if err != nil {
			return err
		}
		health, err := poolHealth(tx)
		if err != nil {
			return err
		}
		oldHealth := maps.Clone(health)
		updated := make(map[string]bool)
		for _, next := range observations {
			if !available[next.Tag] {
				continue
			}
			prev := health[next.Tag]
			if next.CheckedAt <= prev.CheckedAt {
				continue
			}
			next.Country = strings.ToUpper(strings.TrimSpace(next.Country))
			if !hasPoolRegion(next) || next.GeoUpdatedAt < prev.GeoUpdatedAt {
				next.Country, next.IPv4, next.IPv6, next.GeoUpdatedAt = prev.Country, prev.IPv4, prev.IPv6, prev.GeoUpdatedAt
			}
			health[next.Tag] = next
			updated[next.Tag] = true
		}
		var writes []model.OutboundHealth
		var removed []string
		for tag, h := range health {
			if !available[tag] {
				removed = append(removed, tag)
				delete(health, tag)
			} else if updated[tag] {
				writes = append(writes, h)
			}
		}
		for batch := range slices.Chunk(removed, 200) {
			if err := tx.Where("tag IN ?", batch).Delete(&model.OutboundHealth{}).Error; err != nil {
				return err
			}
		}
		if len(writes) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(writes, 50).Error; err != nil {
				return err
			}
		}
		if policy.AutoRegion {
			regionsChanged, err = syncPoolRegions(tx, policy, nodes, occupied, health)
		}
		if err != nil || regionsChanged || len(writes)+len(removed) == 0 {
			return err
		}
		pools, err := listOutboundPools(tx)
		if err != nil {
			return err
		}
		for _, pool := range pools {
			if !maps.Equal(PoolMemberWeights(pool, oldHealth), PoolMemberWeights(pool, health)) {
				weightsChanged = true
				break
			}
		}
		return nil
	})
	if err == nil && regionsChanged {
		websocket.BroadcastInvalidate(websocket.MessageTypeOutboundPools)
	}
	if err == nil && (weightsChanged || regionsChanged) {
		(&XrayService{}).SetToNeedReconcile()
	}
	return err
}

func knownPoolTags(db *gorm.DB) (map[string]bool, error) {
	var ids []int
	if err := db.Model(&model.OutboundPool{}).Unscoped().Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	tags := make(map[string]bool, len(ids))
	for _, id := range ids {
		tags[model.OutboundPoolTag(id)] = true
	}
	return tags, nil
}

func poolActivationTags(cfg poolTemplateTags) (map[string]bool, error) {
	occupied := cfg.occupiedTags()
	var inbounds []string
	if err := database.GetDB().Model(&model.Inbound{}).Where("node_id IS NULL").Pluck("tag", &inbounds).Error; err != nil {
		return nil, err
	}
	for _, tag := range inbounds {
		if strings.HasPrefix(tag, poolInternalPrefix) {
			occupied[tag] = true
		}
	}
	if cfg.Routing.Script != "" && cfg.Routing.DomainStrategy == nil && len(cfg.Routing.Rules) == 0 {
		return nil, errors.New("outbound pools require rule-based Xray routing")
	}
	for tag := range occupied {
		if strings.HasPrefix(tag, poolInternalPrefix) {
			return nil, fmt.Errorf("tag %q conflicts with the internal outbound pool namespace", tag)
		}
	}
	return occupied, nil
}

// Templates without pool tag names need no tag-reservation query. JSON string
// escapes may encode a tag's prefix, so leave those to the decoder.
func needsPoolTagValidation(template string) bool {
	return strings.Contains(template, "xui-pool-") || strings.Contains(template, poolInternalPrefix) || strings.Contains(template, `\u`)
}

func checkPoolTemplateTagsTx(tx *gorm.DB, template string) error {
	var cfg poolTemplateTags
	if err := json.Unmarshal([]byte(template), &cfg); err != nil {
		return err
	}
	occupied := cfg.occupiedTags()
	managed, err := knownPoolTags(tx)
	if err != nil {
		return err
	}
	if len(managed) == 0 {
		return nil
	}
	for tag := range occupied {
		if managed[tag] {
			return fmt.Errorf("tag %q is reserved by an outbound pool", tag)
		}
	}
	for tag := range occupied {
		if strings.HasPrefix(tag, poolInternalPrefix) {
			var count int64
			if err := tx.Model(&model.OutboundPool{}).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return fmt.Errorf("tag %q conflicts with the internal outbound pool namespace", tag)
			}
		}
	}
	return nil
}
