package service

import (
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"
	"github.com/mhsanaei/3x-ui/v3/internal/util/json_util"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Serialize edits of one client through the committed binding and its runtime
// acknowledgement. Successful idle entries are dropped; a failed application
// remains eligible for an identical retry.
type clientEgressEdit struct {
	sync.Mutex
	users int
	retry bool
}

var clientEgressEdits = struct {
	sync.Mutex
	clients map[int]*clientEgressEdit
}{clients: make(map[int]*clientEgressEdit)}

func lockClientEgressEdit(id int) *clientEgressEdit {
	clientEgressEdits.Lock()
	edit := clientEgressEdits.clients[id]
	if edit == nil {
		edit = &clientEgressEdit{}
		clientEgressEdits.clients[id] = edit
	}
	edit.users++
	clientEgressEdits.Unlock()
	edit.Lock()
	return edit
}

func (e *clientEgressEdit) release(id int) {
	clientEgressEdits.Lock()
	e.users--
	if e.users == 0 && !e.retry {
		delete(clientEgressEdits.clients, id)
	}
	clientEgressEdits.Unlock()
	e.Unlock()
}

func clientRenameUsesEgress(existing *model.ClientRecord, newEmail string, inbounds []int) (bool, error) {
	if existing.Email == newEmail {
		return false, nil
	}
	if existing.OutboundTag != "" {
		return true, nil
	}
	if len(inbounds) == 0 {
		return false, nil
	}
	defaultTag, err := (&SettingService{}).GetDefaultOutboundTag()
	if err != nil || defaultTag != "" {
		return defaultTag != "", err
	}
	db := database.GetDB()
	var tags []string
	if err := db.Model(&model.Inbound{}).Where("id IN ? AND enable = ? AND node_id IS NULL", inbounds, true).Pluck("tag", &tags).Error; err != nil {
		return false, err
	}
	policies, err := ManagedClientEgressAssignments(db, tags)
	if err != nil {
		return false, err
	}
	for _, users := range policies {
		if users[""] || users[existing.Email] || users[newEmail] {
			return true, nil
		}
	}
	return false, nil
}

// Group clients by listener and exit so a legacy or internal listener can
// reuse a username without inheriting another account's binding.
type clientEgressRoute struct {
	inbound string // empty for the default across managed listeners
	tag     string
	users   []string
}

// A restored template can use standalone Lua. Check before any pool or bridge
// projection appends rules that would otherwise make a valid script look stale.
func checkClientEgressRouter(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var routing map[string]any
	if err := json.Unmarshal(raw, &routing); err != nil {
		return err
	}
	if script, _ := routing["script"].(string); script != "" && !routingScriptRefused(routing) {
		return errors.New("client outbound routing requires a rules-based Xray router: a routing script is configured")
	}
	return nil
}

func validateClientEgressSelection(tag *string) error {
	if tag == nil || *tag == "" {
		return nil
	}
	return validateStoredClientEgressRouter()
}

func validateStoredClientEgressRouter() error {
	raw, err := (&SettingService{}).GetXrayConfigTemplate()
	if err != nil {
		return err
	}
	var template struct{ Routing json_util.RawMessage }
	if err := json.Unmarshal([]byte(raw), &template); err != nil {
		return err
	}
	return checkClientEgressRouter(stripDisabledRules(template.Routing))
}

func injectClientEgress(cfg *xray.Config, inbounds []*model.Inbound, templateRouting []byte) error {
	var inboundTags []string
	mtprotoTags := make(map[string]bool)
	for _, ib := range inbounds {
		if ib.Enable && ib.NodeID == nil && ib.Tag != "" {
			inboundTags = append(inboundTags, ib.Tag)
			if ib.Protocol == model.MTProto {
				mtprotoTags[ib.Tag] = true
			}
		}
	}
	managedRoutes, err := collectNodeClientEgress(cfg)
	if err != nil {
		return err
	}
	if len(inboundTags) == 0 && len(managedRoutes) == 0 {
		return nil
	}
	slices.Sort(inboundTags)
	defaultTag, err := (&SettingService{}).GetDefaultOutboundTag()
	if err != nil {
		return err
	}
	var bindings []struct{ Email, OutboundTag, InboundTag string }
	if err := database.GetDB().Model(&model.ClientRecord{}).
		Select("clients.email, clients.outbound_tag, i.tag AS inbound_tag").
		Joins("JOIN client_inbounds ci ON ci.client_id = clients.id JOIN inbounds i ON i.id = ci.inbound_id").
		Where("clients.outbound_tag <> '' AND i.node_id IS NULL AND i.enable = ? AND i.tag <> ''", true).
		Order("i.tag, clients.outbound_tag, clients.email").Scan(&bindings).Error; err != nil {
		return err
	}

	var routes []clientEgressRoute
	for _, b := range bindings {
		if len(routes) == 0 || routes[len(routes)-1].tag != b.OutboundTag || routes[len(routes)-1].inbound != b.InboundTag {
			routes = append(routes, clientEgressRoute{inbound: b.InboundTag, tag: b.OutboundTag})
		}
		route := &routes[len(routes)-1]
		route.users = append(route.users, b.Email)
	}
	if defaultTag != "" && len(inboundTags) > 0 {
		routes = append(routes, clientEgressRoute{tag: defaultTag})
	}
	routes = append(managedRoutes, routes...)
	if len(routes) == 0 {
		return nil
	}

	// The sidecar uses bounded SOCKS usernames for long or reserved identities.
	// Both locally bound and controller-managed streams authenticate with them.
	for _, route := range routes {
		if mtprotoTags[route.inbound] {
			for i, email := range route.users {
				route.users[i] = mtproto.RelayUsername(email)
			}
		}
	}

	if err := checkClientEgressRouter(templateRouting); err != nil {
		return err
	}

	routing := map[string]any{}
	if len(cfg.RouterConfig) > 0 {
		if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
			return err
		}
	}
	if routing == nil {
		routing = map[string]any{}
	}

	var outbounds []json.RawMessage
	if len(cfg.OutboundConfigs) > 0 {
		if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
			return err
		}
	}
	protocols := make(map[string]string, len(outbounds))
	var dropTag string
	for _, raw := range outbounds {
		var ob struct{ Tag, Protocol string }
		if err := json.Unmarshal(raw, &ob); err != nil {
			return err
		}
		protocols[ob.Tag] = strings.ToLower(ob.Protocol)
		if dropTag == "" && protocols[ob.Tag] == "blackhole" {
			dropTag = ob.Tag
		}
	}
	for i := range routes {
		if _, exists := protocols[routes[i].tag]; exists {
			continue
		}
		// A subscription node may disappear between refreshes. Keep the
		// assignment and drop its traffic until that specific node returns.
		if dropTag == "" {
			dropTag = "xui-egress-unavailable"
			for protocols[dropTag] != "" || routingTagIsBalancer(routing, dropTag) {
				dropTag += "-"
			}
			raw, err := json.Marshal(map[string]string{"protocol": "blackhole", "tag": dropTag})
			if err != nil {
				return err
			}
			outbounds = append(outbounds, raw)
			cfg.OutboundConfigs, err = json.Marshal(outbounds)
			if err != nil {
				return err
			}
		}
		routes[i].tag = dropTag
	}

	// Preserve the template's actual allow/deny order. A matching ordinary
	// allow before a deny still permits the connection, via its selected exit.
	// Infrastructure and block rules retain their original targets. Untouched
	// users always reach the original rules in their original order.
	rules, _ := routing["rules"].([]any)
	dnsGroups := collectPrivateDnsAllowGroups(json.RawMessage(cfg.DNSConfig))
	protected := func(rule map[string]any) bool {
		tag, _ := rule["outboundTag"].(string)
		return protocols[tag] == "blackhole" || protocols[tag] == "dns" || managedDnsAllowRule(rule, dnsGroups)
	}
	lastProtected := -1
	for i, item := range rules {
		if rule, ok := item.(map[string]any); ok && protected(rule) {
			lastProtected = i
		}
	}
	merged := make([]any, 0, len(rules)+len(routes))
	for _, item := range rules[:lastProtected+1] {
		if rule, ok := item.(map[string]any); ok && !protected(rule) {
			for _, route := range routes {
				if matched := route.rule(rule, inboundTags); matched != nil {
					merged = append(merged, matched)
				}
			}
		}
		merged = append(merged, item)
	}
	for _, route := range routes {
		merged = append(merged, route.rule(nil, inboundTags))
	}
	routing["rules"] = append(merged, rules[lastProtected+1:]...)
	cfg.RouterConfig, err = json.Marshal(routing)
	return err
}

func (r clientEgressRoute) rule(original map[string]any, inboundTags []string) map[string]any {
	if r.inbound != "" {
		inboundTags = []string{r.inbound}
	}
	if allowed := readInboundTags(original["inboundTag"]); len(allowed) > 0 {
		inboundTags = slices.DeleteFunc(slices.Clone(inboundTags), func(tag string) bool { return !slices.Contains(allowed, tag) })
		if len(inboundTags) == 0 {
			return nil
		}
	}
	users := r.users
	if allowed := readInboundTags(original["user"]); len(allowed) > 0 && users != nil {
		users = slices.DeleteFunc(slices.Clone(users), func(email string) bool {
			for _, matcher := range allowed {
				if pattern, ok := strings.CutPrefix(matcher, "regexp:"); ok && pattern != "" {
					if matches, _ := regexp.MatchString(pattern, email); matches {
						return false
					}
				} else if matcher == email {
					return false
				}
			}
			return true
		})
		if len(users) == 0 {
			return nil
		}
	}
	rule := map[string]any{"type": "field"}
	maps.Copy(rule, original)
	delete(rule, "balancerTag")
	delete(rule, "ruleTag") // only the original rule owns its ID
	rule["inboundTag"] = inboundTags
	rule["outboundTag"] = r.tag
	if users != nil {
		exact := slices.Clone(users)
		for i, email := range exact {
			if strings.HasPrefix(email, "regexp:") {
				exact[i] = "regexp:^" + regexp.QuoteMeta(email) + "$"
			}
		}
		rule["user"] = exact
	}
	return rule
}
