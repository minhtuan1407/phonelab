package control

import (
	"context"
	"errors"
	"time"
)

// ColdBackend avoids stopping a known-fragile Wi-Fi driver on a live system.
// Files are selected for the next boot, then the actual association is checked.
type ColdBackend interface {
	Stage(context.Context, Config) error
	RestoreSaved(context.Context, Checkpoint) error
	VerifyAfterBoot(context.Context, Config) error
	BootID() (string, error)
	Restart(context.Context) error
}

func wifiChanged(a, b Config) bool { return !a.WiFi.Equal(b.WiFi) || a.WiFiClient != b.WiFiClient }

func wifiOutcome(id, state string, c Config) Outcome {
	out := Outcome{ID: id, State: state, SSID: c.WiFi.SSID, WiFiMode: "hotspot"}
	if c.WiFiClient.Enabled {
		out.SSID = c.WiFiClient.SSID
		out.WiFiMode = "client"
	}
	return out
}

func (m *Manager) coldFailure(code string) (Outcome, error) {
	id := ""
	if m.pending != nil {
		id = m.pending.ID
	}
	return m.publish(Outcome{ID: id, State: "recovery_failed", ErrorCode: code}), errors.New(code)
}

func (m *Manager) stageCold(ctx context.Context, b ColdBackend, before Checkpoint, c Config, id string) (Outcome, error) {
	boot, err := b.BootID()
	if err != nil || !uuidPattern.MatchString(boot) {
		return m.publish(Outcome{ID: id, State: "failed", ErrorCode: "boot_id_unavailable"}), errors.New("boot_id_unavailable")
	}
	p := Pending{ID: id, Before: before, Desired: c, Phase: "staging", BootID: boot}
	if err = m.store.Save(p); err != nil {
		return m.publish(Outcome{ID: id, State: "failed", ErrorCode: "checkpoint_save_failed"}), errors.New("checkpoint_save_failed")
	}
	m.pending = &p
	m.deadline = time.Time{}
	m.publish(wifiOutcome(id, "applying", c))
	if err = b.Stage(ctx, c); err != nil {
		out, _ := m.rollbackCold("stage_failed")
		return out, errors.New("stage_failed")
	}
	stored, err := m.backend.Snapshot(ctx)
	if err != nil || !stored.Config.Equal(c) {
		out, _ := m.rollbackCold("stage_failed")
		return out, errors.New("stage_failed")
	}
	p.Phase = "activate"
	if err = m.store.Save(p); err != nil {
		out, _ := m.rollbackCold("checkpoint_save_failed")
		return out, errors.New("checkpoint_save_failed")
	}
	return m.publish(wifiOutcome(id, "pending_restart", c)), nil
}

func (m *Manager) recoverCold(ctx context.Context) (Outcome, error) {
	p := m.pending
	b, ok := m.backend.(ColdBackend)
	if !ok {
		return m.coldFailure("cold_recovery_unavailable")
	}
	boot, err := b.BootID()
	if err != nil || !uuidPattern.MatchString(boot) {
		return m.coldFailure("boot_id_unavailable")
	}
	switch p.Phase {
	case "staging":
		return m.rollbackCold("interrupted_staging")
	case "activate":
		if boot == p.BootID {
			stored, err := m.backend.Snapshot(ctx)
			if err != nil || !stored.Config.Equal(p.Desired) {
				return m.rollbackCold("staged_profile_mismatch")
			}
			return m.publish(wifiOutcome(p.ID, "pending_restart", p.Desired)), nil
		}
		if err = b.VerifyAfterBoot(ctx, p.Desired); err != nil {
			if ctx.Err() != nil {
				return m.coldFailure("boot_verification_interrupted")
			}
			out, _ := m.rollbackCold("boot_connection_failed")
			return out, errors.New("boot_connection_failed")
		}
		p.Phase = "confirm"
		p.BootID = boot
		if err = m.store.Save(*p); err != nil {
			out, _ := m.rollbackCold("commit_failed")
			return out, errors.New("commit_failed")
		}
		m.deadline = m.now().Add(ConfirmationWindow)
		return m.publish(wifiOutcome(p.ID, "pending_confirmation", p.Desired)), nil
	case "confirm":
		return m.rollbackCold("helper_restarted")
	case "restore":
		// Complete any interrupted file restoration, but never request a
		// second automatic restart after the first request was recorded.
		if err = b.RestoreSaved(ctx, p.Before); err != nil {
			return m.coldFailure("rollback_failed")
		}
		if boot == p.BootID && p.RestoreStaged {
			err = m.backend.Verify(ctx, p.Before.Config)
		} else {
			err = b.VerifyAfterBoot(ctx, p.Before.Config)
		}
		if err != nil {
			return m.coldFailure("rollback_restart_or_verification_required")
		}
		if err = m.store.Clear(); err != nil {
			return m.coldFailure("rollback_failed")
		}
		m.pending = nil
		m.deadline = time.Time{}
		return m.publish(Outcome{ID: p.ID, State: "rolled_back", ErrorCode: "cold_recovery"}), nil
	default:
		return m.coldFailure("invalid_checkpoint")
	}
}

func (m *Manager) rollbackCold(reason string) (Outcome, error) {
	p := m.pending
	b, ok := m.backend.(ColdBackend)
	if !ok {
		return m.coldFailure("cold_recovery_unavailable")
	}
	boot, err := b.BootID()
	if err != nil || !uuidPattern.MatchString(boot) {
		return m.coldFailure("boot_id_unavailable")
	}
	staged := (p.Phase == "staging" || p.Phase == "activate") && p.BootID == boot
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	p.Phase = "restore"
	p.RestoreStaged = staged
	p.BootID = boot
	m.deadline = time.Time{}
	if err = m.store.Save(*p); err != nil {
		return m.coldFailure("rollback_failed")
	}
	m.publish(Outcome{ID: p.ID, State: "rolling_back", ErrorCode: reason})
	if err = b.RestoreSaved(ctx, p.Before); err != nil {
		return m.coldFailure("rollback_failed")
	}
	if staged {
		if err = m.backend.Verify(ctx, p.Before.Config); err != nil {
			return m.coldFailure("rollback_failed")
		}
		if err = m.store.Clear(); err != nil {
			return m.coldFailure("rollback_failed")
		}
		m.pending = nil
		return m.publish(Outcome{ID: p.ID, State: "rolled_back", ErrorCode: reason}), nil
	}
	if err = b.Restart(ctx); err != nil {
		return m.coldFailure("rollback_restart_failed")
	}
	return m.publish(Outcome{ID: p.ID, State: "restart_restoring", ErrorCode: reason}), nil
}

func (b *NetworkBackend) VerifyAfterBoot(ctx context.Context, c Config) error {
	if err := verifyGeneratedHotspotDNS(b.dnsRoot, c.WiFi.DNS); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for {
		if err := b.Verify(ctx, c); err == nil {
			return verifyGeneratedHotspotDNS(b.dnsRoot, c.WiFi.DNS)
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.New("boot_connection_unavailable")
		case <-timer.C:
		}
	}
}
