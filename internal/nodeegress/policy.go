package nodeegress

import "github.com/google/uuid"

// Policy contains only per-node VLESS credentials. Upstream addresses,
// passwords, pool members and strategy always stay at the master.
type Policy struct {
	Channel string  `json:"channel"`
	Routes  []Route `json:"routes"`
}

type Route struct {
	Inbound string `json:"inbound"`
	User    string `json:"user,omitempty"` // empty is this listener's default
	ID      string `json:"id"`
}

func (p Policy) Valid() bool {
	if _, err := uuid.Parse(p.Channel); err != nil || len(p.Channel) != 36 || len(p.Routes) > 100000 {
		return false
	}
	keys := make(map[[2]string]bool, len(p.Routes))
	ids := make(map[string]bool, len(p.Routes))
	for _, r := range p.Routes {
		if _, err := uuid.Parse(r.ID); err != nil || len(r.ID) != 36 || r.Inbound == "" || len(r.Inbound) > 1024 || len(r.User) > 1024 {
			return false
		}
		key := [2]string{r.Inbound, r.User}
		if keys[key] || ids[r.ID] {
			return false
		}
		keys[key] = true
		ids[r.ID] = true
	}
	return true
}
