package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgkern"
	"github.com/mhsanaei/3x-ui/v3/internal/amneziawgnet"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// The normalized client binding is authoritative even for an imported row
// whose inbound settings only contain the peer's credentials and addresses.
func loadKernelXrayPeers(tx *gorm.DB, inbounds []*model.Inbound) error {
	byID := map[int]*model.Inbound{}
	var ids []int
	var tags []string
	for _, ib := range inbounds {
		if ib != nil && ib.Enable && ib.NodeID == nil && ib.Protocol == model.AmneziaWG && amneziawgKernelMode(ib) {
			id, tag := ib.Id, ib.Tag
			ib.KernelRelayPort = func() int { return runningKernelRelayPort(id, tag) }
			tags = append(tags, tag)
			byID[ib.Id] = ib
			ids = append(ids, ib.Id)
			ib.KernelXrayPeers = make(map[string]bool)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var defaultTag string
	if err := tx.Model(&model.Setting{}).Where("key = ?", "defaultOutboundTag").Limit(1).Pluck("value", &defaultTag).Error; err != nil {
		return err
	}
	managed, err := ManagedClientEgressAssignments(tx, tags)
	if err != nil {
		return err
	}
	for _, ib := range byID {
		inst, _ := amneziawg.InstanceFromInbound(ib)
		for _, peer := range inst.Peers {
			if defaultTag != "" || managed[ib.Tag][""] || managed[ib.Tag][peer.Email] {
				ib.KernelXrayPeers[peer.Email] = true
			}
		}
	}
	if defaultTag != "" {
		return nil
	}
	var bindings []struct {
		InboundID int
		Email     string
	}
	err = tx.Table("client_inbounds ci").Select("ci.inbound_id, clients.email").
		Joins("JOIN clients ON clients.id = ci.client_id").
		Where("ci.inbound_id IN ? AND clients.outbound_tag <> ''", ids).Scan(&bindings).Error
	for _, b := range bindings {
		byID[b.InboundID].KernelXrayPeers[b.Email] = true
	}
	return err
}

// Every kernel manager write, including a periodic plan read before a user
// edit, refreshes its per-peer capture policy while holding the manager lock.
func refreshKernelRouting(id int) (amneziawgkern.Desired, bool, error) {
	var row model.Inbound
	var desired amneziawgkern.Desired
	db := database.GetDB()
	if db == nil {
		return desired, false, errors.New("kernel egress database unavailable")
	}
	if err := db.Where("id = ? AND protocol = ? AND enable = ? AND node_id IS NULL", id, model.AmneziaWG, true).Limit(1).Find(&row).Error; err != nil {
		return desired, false, err
	}
	if row.Id == 0 || !amneziawgKernelMode(&row) {
		return desired, false, nil
	}
	built, err := (&InboundService{}).buildInboundForLocalRuntime(db, &row)
	if err != nil {
		return desired, false, err
	}
	inst, ok := amneziawg.InstanceFromInbound(built)
	return amneziawgkern.Desired{Instance: inst, EgressInterface: inst.ExternalInterface}, ok, nil
}

func kernelRelayUserLevel(policy []byte) uint32 {
	var p struct{ Levels map[string]json.RawMessage }
	_ = json.Unmarshal(policy, &p)
	for level := uint32(math.MaxUint32); ; level-- {
		if _, ok := p.Levels[strconv.FormatUint(uint64(level), 10)]; !ok {
			return level
		}
	}
}

func runningKernelRelayPort(id int, tag string) int {
	p := currentXrayProcess()
	if p == nil || !p.IsRunning() {
		return 0
	}
	cfg := p.GetConfig()
	if cfg == nil {
		return 0
	}
	pass := amneziawgnet.KernelSocksPassword(id)
	for _, ib := range cfg.InboundConfigs {
		if ib.Tag == tag && ib.Protocol == "socks" && bytes.Equal(ib.Listen, []byte(`"127.0.0.1"`)) {
			// All accounts on this generated listener use the same unique credential.
			if bytes.Contains(ib.Settings, []byte(`"pass":"`+pass+`"`)) {
				return ib.Port
			}
		}
	}
	return 0
}

func chooseKernelRelayPort(inst amneziawg.Instance, blocked map[int]bool) (int, error) {
	if p := runningKernelRelayPort(inst.Id, inst.Tag); p > 0 && !blocked[p] {
		return p, nil
	}
	// Prefer a stable port below the panel's reserved sidecar ranges. Probe both SOCKS transports.
	const low, slots = 40000, 22000
	var lc net.ListenConfig
	ctx := context.Background()
	for step := 0; step < slots; step++ {
		port := low + (inst.Id%slots+step)%slots
		if blocked[port] {
			continue
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		tcp, err := lc.Listen(ctx, "tcp4", addr)
		if err != nil {
			continue
		}
		udp, err := lc.ListenPacket(ctx, "udp4", addr)
		tcp.Close()
		if err == nil {
			udp.Close()
			return port, nil
		}
	}
	return 0, errors.New("no local TCP/UDP port available for the kernel AmneziaWG relay")
}

func kernelClaimedPorts(cfg *xray.Config, inbounds []*model.Inbound) map[int]bool {
	ports := map[int]bool{}
	for _, ib := range cfg.InboundConfigs {
		ports[ib.Port] = true
	}
	for _, ib := range inbounds {
		if ib.NodeID == nil && ib.Enable {
			ports[ib.Port] = true
		}
	}
	return ports
}
