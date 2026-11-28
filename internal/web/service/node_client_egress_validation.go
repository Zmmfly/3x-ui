package service

import (
	"context"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/runtime"
)

func checkManagedEgressCapability(id int) error {
	manager := runtime.GetManager()
	if manager == nil {
		return fmt.Errorf("cannot verify client egress on node %d", id)
	}
	rt, err := manager.RuntimeFor(&id)
	if err != nil {
		return err
	}
	checker, ok := rt.(interface{ CheckClientEgress(context.Context) error })
	if !ok {
		return fmt.Errorf("cannot verify client egress capability on node %d", id)
	}
	ctx, cancel := nodePushContext()
	defer cancel()
	return checker.CheckClientEgress(ctx)
}

func checkInboundClientEgress(ib *model.Inbound, clients []model.Client) error {
	if ib.NodeID == nil {
		return nil
	}
	selected := slices.ContainsFunc(clients, func(c model.Client) bool { return c.OutboundTag != nil && *c.OutboundTag != "" })
	if !selected {
		tag, err := (&SettingService{}).GetDefaultOutboundTag()
		if err != nil {
			return err
		}
		selected = tag != ""
	}
	if !selected {
		return nil
	}
	return checkManagedEgressCapability(*ib.NodeID)
}

// Changing the panel default also changes every remote managed inbound.
// Negotiate once per affected node before committing a value old nodes drop.
func (s *SettingService) checkDefaultClientEgress(next *string) error {
	if next == nil || *next == "" {
		return nil
	}
	old, err := s.GetDefaultOutboundTag()
	if err != nil || old == *next {
		return err
	}
	var ids []int
	if err := database.GetDB().Table("inbounds i").Distinct("i.node_id").Joins("JOIN nodes n ON n.id=i.node_id").Where("i.enable = ? AND n.enable = ?", true, true).Pluck("i.node_id", &ids).Error; err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(nodeFanoutConcurrency)
	for _, id := range ids {
		group.Go(func() error { return checkManagedEgressCapability(id) })
	}
	return group.Wait()
}
