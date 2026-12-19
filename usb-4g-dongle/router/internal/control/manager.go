package control

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

const ConfirmationWindow = 90 * time.Second

type Backend interface {
	Snapshot(context.Context) (Checkpoint, error)
	Apply(context.Context, Config) error
	Verify(context.Context, Config) error
	// Restore must verify the old profiles and active Wi-Fi controller state.
	Restore(context.Context, Checkpoint) error
}

type Outcome struct {
	ID               string `json:"id,omitempty"`
	State            string `json:"state"`
	ErrorCode        string `json:"error_code,omitempty"`
	SSID             string `json:"ssid,omitempty"`
	WiFiMode         string `json:"wifi_mode,omitempty"`
	RemainingSeconds int    `json:"remaining_seconds,omitempty"`
}

type Manager struct {
	mu                   sync.Mutex
	statusMu             sync.RWMutex
	backend              Backend
	store                PendingStore
	now                  func() time.Time
	pending              *Pending
	deadline, retryAfter time.Time
	status               Outcome
	statusDeadline       time.Time
	rollbackReason       string
}

func NewManager(backend Backend, store PendingStore, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{backend: backend, store: store, now: now, status: Outcome{State: "idle"}}
}

func (m *Manager) publish(out Outcome) Outcome {
	m.statusMu.Lock()
	m.status = out
	m.statusDeadline = m.deadline
	m.statusMu.Unlock()
	return m.Status()
}

func (m *Manager) Status() Outcome {
	m.statusMu.RLock()
	out, deadline := m.status, m.statusDeadline
	m.statusMu.RUnlock()
	if out.State == "pending_confirmation" {
		out.RemainingSeconds = max(0, int(math.Ceil(deadline.Sub(m.now()).Seconds())))
	}
	return out
}

func (m *Manager) Propose(ctx context.Context, c Config, id string) (Outcome, error) {
	if err := c.Validate(); err != nil {
		return Outcome{ID: id, State: "failed", ErrorCode: err.Error()}, err
	}
	if !validID.MatchString(id) {
		return Outcome{}, errors.New("invalid_operation_id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil {
		return m.Status(), errors.New("confirmation_or_recovery_pending")
	}
	if p, err := m.store.Load(); err != nil || p != nil {
		return m.Status(), errors.New("checkpoint_recovery_required")
	}
	before, err := m.backend.Snapshot(ctx)
	if err != nil {
		return m.publish(Outcome{ID: id, State: "failed", ErrorCode: "snapshot_failed"}), errors.New("snapshot_failed")
	}
	if c.WiFi.Password == "" {
		c.WiFi.Password = before.Config.WiFi.Password
	}
	if c.WiFiClient.Password == "" && c.WiFiClient.SSID == before.Config.WiFiClient.SSID {
		c.WiFiClient.Password = before.Config.WiFiClient.Password
	}
	if c.Cellular.ClearPassword {
		c.Cellular.Password = ""
	} else if c.Cellular.Password == "" {
		c.Cellular.Password = before.Config.Cellular.Password
	}
	c.Cellular.ClearPassword = false
	if err = c.Validate(); err != nil || c.WiFi.Password == "" || c.WiFiClient.SSID != "" && c.WiFiClient.Password == "" {
		return m.publish(Outcome{ID: id, State: "failed", ErrorCode: "invalid_retained_credentials"}), errors.New("invalid_retained_credentials")
	}
	if c.Equal(before.Config) {
		return m.publish(Outcome{ID: id, State: "applied"}), nil
	}
	if cold, ok := m.backend.(ColdBackend); ok && wifiChanged(before.Config, c) {
		return m.stageCold(ctx, cold, before, c, id)
	}
	p := Pending{ID: id, Before: before, Desired: c}
	if err = m.store.Save(p); err != nil {
		return m.publish(Outcome{ID: id, State: "failed", ErrorCode: "checkpoint_save_failed"}), errors.New("checkpoint_save_failed")
	}
	m.pending = &p
	m.deadline = time.Time{}
	m.publish(Outcome{ID: id, State: "applying"})
	if err = m.backend.Apply(ctx, c); err != nil {
		out, _ := m.rollback("apply_failed")
		return out, errors.New("apply_failed")
	}
	if err = m.backend.Verify(ctx, c); err != nil {
		out, _ := m.rollback("readback_mismatch")
		return out, errors.New("readback_mismatch")
	}
	if !wifiChanged(before.Config, c) {
		if err = m.store.Clear(); err != nil {
			out, _ := m.rollback("commit_failed")
			return out, errors.New("commit_failed")
		}
		m.pending = nil
		return m.publish(Outcome{ID: id, State: "applied"}), nil
	}
	m.deadline = m.now().Add(ConfirmationWindow)
	return m.publish(Outcome{ID: id, State: "pending_confirmation", SSID: c.WiFi.SSID}), nil
}

// Rollback has its own bounded lifetime. A disconnected browser must not
// cancel restoration of the last confirmed management connection.
func (m *Manager) rollback(reason string) (Outcome, error) {
	p := m.pending
	if p == nil {
		return m.Status(), nil
	}
	if p.Phase != "" {
		return m.rollbackCold(reason)
	}
	if reason != "" {
		m.rollbackReason = reason
	}
	reason = m.rollbackReason
	m.publish(Outcome{ID: p.ID, State: "rolling_back", ErrorCode: reason})
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	err := m.backend.Restore(ctx, p.Before)
	if err == nil {
		err = m.store.Clear()
	}
	if err != nil {
		m.retryAfter = m.now().Add(5 * time.Second)
		return m.publish(Outcome{ID: p.ID, State: "recovery_failed", ErrorCode: "rollback_failed"}), errors.New("rollback_failed")
	}
	m.pending = nil
	m.deadline = time.Time{}
	return m.publish(Outcome{ID: p.ID, State: "rolled_back", ErrorCode: reason}), nil
}

func (m *Manager) Confirm(ctx context.Context, id string) (Outcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || id != m.pending.ID || m.Status().State != "pending_confirmation" {
		return m.Status(), errors.New("no_matching_pending_change")
	}
	if !m.now().Before(m.deadline) {
		out, _ := m.rollback("confirmation_timeout")
		return out, errors.New("confirmation_expired")
	}
	verify := m.backend.Verify
	if cold, ok := m.backend.(ColdBackend); ok && m.pending.Phase == "confirm" {
		verify = cold.VerifyAfterBoot
	}
	if err := verify(ctx, m.pending.Desired); err != nil {
		out, _ := m.rollback("readback_mismatch")
		return out, errors.New("readback_mismatch")
	}
	if err := m.store.Clear(); err != nil {
		out, _ := m.rollback("commit_failed")
		return out, errors.New("commit_failed")
	}
	m.pending = nil
	m.deadline = time.Time{}
	return m.publish(Outcome{ID: id, State: "confirmed"}), nil
}

func (m *Manager) CheckTimeout(context.Context) (Outcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return m.Status(), nil
	}
	if m.Status().State == "recovery_failed" {
		if m.pending.Phase != "" {
			return m.Status(), nil
		}
		if m.now().Before(m.retryAfter) {
			return m.Status(), nil
		}
		return m.rollback("")
	}
	if !m.deadline.IsZero() && !m.now().Before(m.deadline) {
		return m.rollback("confirmation_timeout")
	}
	return m.Status(), nil
}

func (m *Manager) Recover(ctx context.Context) (Outcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.store.Load()
	if err != nil {
		return m.publish(Outcome{State: "recovery_failed", ErrorCode: "invalid_checkpoint"}), errors.New("invalid_checkpoint")
	}
	if p == nil {
		return m.Status(), nil
	}
	m.pending = p
	if p.Phase != "" {
		return m.recoverCold(ctx)
	}
	if _, cold := m.backend.(ColdBackend); cold && wifiChanged(p.Before.Config, p.Desired) {
		return m.rollbackCold("legacy_wifi_recovery")
	}
	return m.rollback("helper_restarted")
}

func (m *Manager) Cancel(_ context.Context, id string) (Outcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || id != m.pending.ID {
		return m.Status(), errors.New("no_matching_pending_change")
	}
	return m.rollback("operator_cancelled")
}
