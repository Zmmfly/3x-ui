package service

import (
	"encoding/json"
	"errors"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
)

// ManagedClientEgressAssignments returns the identities for which a native
// sidecar must hand traffic to its relay. The empty identity is an inbound
// default. Ordinary users on the same satellite retain their own routing.
func ManagedClientEgressAssignments(tx *gorm.DB, tags []string) (map[string]map[string]bool, error) {
	found := make(map[string]map[string]bool)
	if len(tags) == 0 {
		return found, nil
	}
	if tx == nil {
		tx = database.GetDB()
	}
	wanted := make(map[string]bool, len(tags))
	for _, tag := range tags {
		wanted[tag] = true
	}
	var rows []model.NodeClientEgress
	if err := tx.Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		p := nodeegress.Policy{Channel: row.Channel}
		if err := json.Unmarshal([]byte(row.Routes), &p.Routes); err != nil {
			return nil, err
		}
		if !p.Valid() {
			return nil, errors.New("invalid stored node client egress policy")
		}
		for _, r := range p.Routes {
			if wanted[r.Inbound] {
				if found[r.Inbound] == nil {
					found[r.Inbound] = make(map[string]bool)
				}
				found[r.Inbound][r.User] = true
			}
		}
	}
	return found, nil
}
