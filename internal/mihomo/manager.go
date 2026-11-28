package mihomo

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
)

var local Manager

// Local returns the panel's bridge shared by runtime reconciliation and probes.
func Local() *Manager { return &local }

// Manager owns the live bridge and its last preview. A candidate starts
// alongside the live core and only takes ownership after Xray accepts its
// new handlers. GUI previews and reconciles can run concurrently.
type Manager struct {
	applyMu sync.Mutex
	mu      sync.Mutex
	pending *Plan
	active  *process
}

func (m *Manager) planFor(bp *blueprint, id [sha256.Size]byte) (*Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil && m.active.alive() && m.active.plan.id == id {
		return m.active.plan, nil
	}
	if m.pending != nil && m.pending.id == id {
		return m.pending, nil
	}
	port, err := availablePort()
	if err != nil {
		return nil, err
	}
	p, err := newPlan(bp, id, port, true)
	if err == nil {
		m.pending = p
	}
	return p, err
}

// Stage starts a candidate and waits for its authenticated listener to bind
// both TCP and UDP. A successful call must be finished with Xray's result.
func (m *Manager) Stage(plan *Plan) (finish func(applied bool) error, err error) {
	m.applyMu.Lock()
	m.mu.Lock()
	old := m.active
	m.mu.Unlock()
	if (old == nil && plan == nil) || (old != nil && old.plan == plan && old.alive()) {
		return func(bool) error {
			m.applyMu.Unlock()
			return nil
		}, nil
	}

	// Two overlay instances using the same identity concurrently can rotate
	// keys or corrupt state. Validate first, then stop the previous owner.
	// Its original port and keys remain usable if the candidate is refused.
	exclusive := old != nil && old.alive() && old.plan.sharesState(plan)
	if exclusive {
		if err := validateDocument(plan.document); err != nil {
			m.applyMu.Unlock()
			return nil, err
		}
		old.stop()
	}
	restore := func() error {
		if !exclusive {
			return nil
		}
		previous, err := start(old.plan)
		if err != nil {
			return fmt.Errorf("restore previous Mihomo bridge: %w", err)
		}
		m.mu.Lock()
		m.active = previous
		m.mu.Unlock()
		return nil
	}

	var next *process
	if plan != nil {
		next, err = start(plan)
		if err != nil {
			m.mu.Lock()
			if m.pending == plan {
				m.pending = nil // a listener may have taken the reserved port
			}
			m.mu.Unlock()
			err = errors.Join(err, restore())
			m.applyMu.Unlock()
			return nil, err
		}
	}
	return func(applied bool) error {
		defer m.applyMu.Unlock()
		if !applied {
			next.stop()
			return restore()
		}
		m.mu.Lock()
		m.active = next
		if m.pending == plan {
			m.pending = nil
		}
		m.mu.Unlock()
		old.stop()
		return nil
	}, nil
}

// Replaces reports whether a different set of native handlers is being staged.
func (m *Manager) Replaces(plan *Plan) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		return plan != nil
	}
	return m.active.plan != plan
}

// Crashed lets the existing Xray watchdog restore a bridge that exits while
// Xray itself is still healthy.
func (m *Manager) Crashed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active != nil && !m.active.alive()
}

func (m *Manager) Stop() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	old := m.active
	m.active, m.pending = nil, nil
	m.mu.Unlock()
	old.stop()
}
