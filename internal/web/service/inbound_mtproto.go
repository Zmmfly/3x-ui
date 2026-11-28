package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/mtproto"

	"gorm.io/gorm"
)

// DesiredMtprotoInstances derives the mtg sidecar configs this panel should be
// running: one instance per enabled local mtproto inbound, serving only the
// secrets of clients that are both enabled in the inbound settings and not
// depletion-disabled in client_traffics. That is the same effective client set
// buildInboundForLocalRuntime pushes on interactive edits, so the reconcile job
// and the push paths agree on one fingerprint — a disagreement would surface
// as a needless mtg restart, and a job that read only the raw settings would
// keep serving depleted clients until an unrelated restart. Inbounds whose
// every secret is filtered away are omitted so Reconcile stops their sidecar.
func (s *InboundService) DesiredMtprotoInstances() ([]mtproto.Instance, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).
		Where("protocol = ? AND enable = ? AND node_id IS NULL", model.MTProto, true).
		Find(&inbounds).Error
	if err != nil {
		return nil, err
	}
	return s.desiredMtprotoInstances(inbounds)
}

// Both mtg and Xray must derive the identity bridge from the same effective
// secrets and panel bindings. The inbound's public settings carry neither
// the decision to use this bridge nor its private port.
func (s *InboundService) desiredMtprotoInstances(inbounds []*model.Inbound) ([]mtproto.Instance, error) {
	db := database.GetDB()
	instances := make([]mtproto.Instance, 0, len(inbounds))
	privatePorts := make(map[int]int)
	for _, ib := range inbounds {
		if ib == nil || ib.NodeID != nil || !ib.Enable || ib.Protocol != model.MTProto {
			continue
		}
		inst, ok := mtproto.InstanceFromInbound(ib)
		if !ok {
			continue
		}
		instances = append(instances, inst)
		if ib.MtprotoClientEgressPort != nil {
			privatePorts[ib.Id] = *ib.MtprotoClientEgressPort
		}
	}
	if len(instances) == 0 {
		return nil, nil
	}
	defaultTag, err := (&SettingService{}).GetDefaultOutboundTag()
	if err != nil {
		return nil, err
	}
	var bound map[string]map[string]bool
	if defaultTag == "" {
		bound, err = mtprotoEgressAccounts(db, instances)
		if err != nil {
			return nil, err
		}
	}
	emails := make([]string, 0)
	for _, inst := range instances {
		for _, e := range inst.Secrets {
			emails = append(emails, e.Name)
		}
	}
	disabled, err := trafficDisabledEmails(db, emails)
	if err != nil {
		return nil, err
	}
	served := instances[:0]
	for _, inst := range instances {
		kept := make([]mtproto.SecretEntry, 0, len(inst.Secrets))
		for _, e := range inst.Secrets {
			if _, off := disabled[e.Name]; !off {
				kept = append(kept, e)
			}
		}
		inst.Secrets = kept
		if len(kept) == 0 {
			continue
		}
		accounts := bound[inst.Tag]
		if defaultTag != "" || len(accounts) != 0 {
			inst.NativeControl = !inst.RouteThroughXray
			if defaultTag == "" && !accounts[""] {
				for _, secret := range kept {
					if !accounts[secret.Name] {
						inst.InheritedSecrets = append(inst.InheritedSecrets, secret.Name)
					}
				}
				if inst.NativeControl {
					inst.DirectSecrets = inst.InheritedSecrets
				}
			}
			inst.ClientEgress, inst.RouteThroughXray, inst.XrayRoutePort = true, true, privatePorts[inst.Id]
		}
		served = append(served, inst)
	}
	return reserveMtprotoClientPorts(served)
}

// A managed panel receives routes by its physical inbound tag. Locally
// configured accounts use the same email but are attached by database ID.
func mtprotoEgressAccounts(db *gorm.DB, instances []mtproto.Instance) (map[string]map[string]bool, error) {
	tags := make([]string, 0, len(instances))
	ids := make([]int, 0, len(instances))
	byID := make(map[int]string, len(instances))
	for _, inst := range instances {
		tags = append(tags, inst.Tag)
		ids = append(ids, inst.Id)
		byID[inst.Id] = inst.Tag
	}
	bound, err := ManagedClientEgressAssignments(db, tags)
	if err != nil {
		return nil, err
	}
	for _, batch := range chunkInts(ids, sqlInChunk) {
		var matches []struct {
			InboundID int
			Email     string
		}
		if err := db.Model(&model.ClientInbound{}).Select("client_inbounds.inbound_id, clients.email").
			Joins("JOIN clients ON clients.id = client_inbounds.client_id").
			Where("client_inbounds.inbound_id IN ? AND clients.outbound_tag <> ''", batch).Scan(&matches).Error; err != nil {
			return nil, err
		}
		for _, row := range matches {
			tag := byID[row.InboundID]
			if bound[tag] == nil {
				bound[tag] = make(map[string]bool)
			}
			bound[tag][row.Email] = true
		}
	}
	return bound, nil
}

// A separate port keeps an old anonymous bridge from accepting a newly
// assigned account during reload. Read all existing reservations once when a
// batch first needs ports; subsequent projections use the persisted values.
func reserveMtprotoClientPorts(instances []mtproto.Instance) ([]mtproto.Instance, error) {
	var pending []int
	for _, inst := range instances {
		if inst.ClientEgress && inst.XrayRoutePort == 0 {
			pending = append(pending, inst.Id)
		}
	}
	if len(pending) == 0 {
		return instances, nil
	}
	assigned := make(map[int]int)
	var failures []error
	err := runSerializedTx(func(tx *gorm.DB) error {
		var rows []model.Inbound
		if err := tx.Select("id, mtproto_client_egress_port, settings").Where("node_id IS NULL AND protocol = ?", model.MTProto).Find(&rows).Error; err != nil {
			return err
		}
		known := make(map[int]int, len(rows))
		legacyPorts := make(map[int]bool)
		for _, row := range rows {
			known[row.Id] = 0
			if row.MtprotoClientEgressPort != nil {
				known[row.Id] = *row.MtprotoClientEgressPort
			}
			var manual struct {
				Port int `json:"routeXrayPort"`
			}
			if json.Unmarshal([]byte(row.Settings), &manual) == nil && manual.Port > 0 {
				legacyPorts[manual.Port] = true
			}
		}
		for _, id := range pending {
			port, exists := known[id]
			if !exists {
				failures = append(failures, fmt.Errorf("MTProto inbound %d no longer exists", id))
				continue
			}
			if port == 0 {
				// Isolate a failed update so PostgreSQL can commit other listeners.
				err := tx.Transaction(func(save *gorm.DB) error {
					var err error
					port, err = freeMtprotoClientPort(save, legacyPorts)
					if err != nil {
						return err
					}
					return save.Table("inbounds").Where("id = ?", id).UpdateColumn("mtproto_client_egress_port", port).Error
				})
				if err != nil {
					failures = append(failures, fmt.Errorf("MTProto inbound %d: %w", id, err))
					continue
				}
			}
			assigned[id] = port
		}
		return nil
	})
	if err != nil {
		clear(assigned)
		failures = append(failures, err)
	}
	kept := instances[:0]
	for _, inst := range instances {
		if inst.ClientEgress && inst.XrayRoutePort == 0 {
			inst.XrayRoutePort = assigned[inst.Id]
			if inst.XrayRoutePort == 0 {
				continue
			}
		}
		kept = append(kept, inst)
	}
	return kept, errors.Join(failures...)
}

func freeMtprotoClientPort(tx *gorm.DB, legacyPorts map[int]bool) (int, error) {
	for range 64 {
		p, err := mtproto.FreeLocalPort()
		if err != nil {
			return 0, err
		}
		if legacyPorts[p] || poolHandoffReserves(p) {
			continue
		}
		listener := &model.Inbound{Listen: "127.0.0.1", Port: p, Protocol: model.VLESS}
		hit, err := checkPortConflictTx(tx, listener, 0)
		if err != nil {
			return 0, err
		}
		if hit == nil {
			return p, nil
		}
	}
	return 0, errors.New("no free loopback port for MTProto client egress")
}

var mtprotoApplyMu sync.Mutex

// Set under mtprotoApplyMu if a guarded worker was stopped after an apply
// failure. The same edit must retry even when this was the only live worker.
var mtprotoEgressRetry bool

// ReconcileMtprotoInstances serializes the post-commit and scheduled apply
// with their reads. An earlier snapshot cannot reinstall a direct worker
// after a newer binding takes effect.
func (s *InboundService) ReconcileMtprotoInstances() ([]mtproto.Instance, error) {
	mtprotoApplyMu.Lock()
	defer mtprotoApplyMu.Unlock()
	return s.reconcileMtprotoInstancesLocked()
}

func (s *InboundService) reconcileMtprotoInstancesLocked() ([]mtproto.Instance, error) {
	desired, err := s.DesiredMtprotoInstances()
	mgr := mtproto.GetManager()
	if err == nil || desired != nil {
		// A partial plan omits only listeners whose newly assigned bridge
		// failed. A failed policy read provides no replacement for healthy
		// workers; the scheduled retry will read the committed policy again.
		err = errors.Join(err, mgr.Reconcile(desired))
	}
	if err == nil {
		mtprotoEgressRetry = false
	}
	return desired, err
}

// ReconcileRunningMtprotoEgress also applies a changed binding when Xray
// itself is down. A routed mtg then waits for its authenticated local bridge.
func (s *InboundService) ReconcileRunningMtprotoEgress() error {
	mtprotoApplyMu.Lock()
	defer mtprotoApplyMu.Unlock()
	if !mtproto.GetManager().HasRunning() && !mtprotoEgressRetry {
		return nil
	}
	_, err := s.reconcileMtprotoInstancesLocked()
	mtprotoEgressRetry = err != nil
	if err != nil {
		logger.Warning("reconcile MTProto client egress:", err)
	}
	return err
}

func (s *InboundService) applyMtprotoInstance(id int) error {
	mtprotoApplyMu.Lock()
	defer mtprotoApplyMu.Unlock()
	var rows []*model.Inbound
	mgr := mtproto.GetManager()
	if err := database.GetDB().Where("id = ? AND enable = ? AND node_id IS NULL AND protocol = ?", id, true, model.MTProto).Find(&rows).Error; err != nil {
		mtprotoEgressRetry = true
		mgr.Remove(id)
		return err
	}
	instances, err := s.desiredMtprotoInstances(rows)
	if err == nil && len(instances) != 0 {
		err = mgr.Ensure(instances[0])
		if err == nil {
			return nil
		}
	}
	if err != nil {
		mtprotoEgressRetry = true
	}
	mgr.Remove(id)
	return err
}

// applyLocalMtproto pushes a single local mtproto inbound's current client set
// to its mtg sidecar right after a client edit commits, so an add, removal,
// re-key or enable-toggle takes effect immediately instead of waiting up to
// 10s for the reconcile job. With a reload-capable mtg the change is applied in
// place without dropping other clients; older binaries fall back to a restart
// inside the manager. It re-reads the inbound so it sees the committed settings,
// filters depleted clients exactly like the reconcile job, and is a no-op for
// node-owned or non-mtproto inbounds. Failures are logged and swallowed: the
// reconcile job is the backstop, and an xray restart cannot help the sidecar.
func (s *InboundService) applyLocalMtproto(inboundId int) {
	inbound, err := s.GetInbound(inboundId)
	if err != nil || inbound == nil || inbound.Protocol != model.MTProto || inbound.NodeID != nil {
		return
	}
	rt, err := s.runtimeFor(inbound)
	if err != nil {
		return
	}
	payload := inbound
	if inbound.Enable {
		if built, bErr := s.buildInboundForLocalRuntime(database.GetDB(), inbound); bErr == nil {
			payload = built
		}
	}
	if err := rt.UpdateInbound(context.Background(), inbound, payload); err != nil {
		logger.Debug("mtproto: immediate client apply failed for inbound", inboundId, ":", err)
	}
}

func (s *InboundService) resetMtprotoClientQuota(email string) {
	s.resetMtprotoClientQuotas([]string{email})
}

// resetMtprotoClientQuotas zeroes the sidecar's own quota counter for each local
// MTProto client in emails, or it keeps blocking a client the panel just reset.
func (s *InboundService) resetMtprotoClientQuotas(emails []string) {
	mgr := mtproto.GetManager()
	if !mgr.HasRunning() || len(emails) == 0 {
		return
	}
	var inbounds []*model.Inbound
	if err := database.GetDB().Model(model.Inbound{}).
		Where("protocol = ? AND node_id IS NULL", model.MTProto).
		Find(&inbounds).Error; err != nil {
		return
	}
	want := make(map[string]struct{}, len(emails))
	for _, e := range emails {
		want[e] = struct{}{}
	}
	var hit []string
	for _, ib := range inbounds {
		inst, ok := mtproto.InstanceFromInbound(ib)
		if !ok {
			continue
		}
		applied := false
		for _, sec := range inst.Secrets {
			if _, ok := want[sec.Name]; !ok {
				continue
			}
			if !applied {
				s.applyLocalMtproto(ib.Id)
				applied = true
			}
			hit = append(hit, sec.Name)
		}
	}
	for _, email := range hit {
		mgr.ResetQuota(email)
	}
}

func (s *InboundService) resetAllMtprotoQuotas() {
	mgr := mtproto.GetManager()
	if !mgr.HasRunning() {
		return
	}
	desired, _ := s.ReconcileMtprotoInstances()
	for _, inst := range desired {
		for _, sec := range inst.Secrets {
			mgr.ResetQuota(sec.Name)
		}
	}
}
