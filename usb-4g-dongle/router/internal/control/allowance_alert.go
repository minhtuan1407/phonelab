package control

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// AlertConfig is write-only on the dashboard. Empty numbers keep the saved values.
type AlertConfig struct {
	ThresholdMB int    `json:"threshold_mb"`
	SMSEnabled  bool   `json:"sms_enabled"`
	From        string `json:"from,omitempty"`
	To          string `json:"to,omitempty"`
}

var alertPhone = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// ErrAlertNotSent means the provider did not accept the message and retry is safe.
var ErrAlertNotSent = errors.New("alert_not_sent")

type alertRetryAfter struct{ until time.Time }

func (e *alertRetryAfter) Error() string { return "alert_rate_limited" }
func (e *alertRetryAfter) Unwrap() error { return ErrAlertNotSent }

var ErrAlertSMSRejected = errors.New("alert_sms_rejected")

func (c AlertConfig) Validate() error {
	if c.ThresholdMB < 1 || c.ThresholdMB > 1000000 {
		return errors.New("invalid_alert_threshold")
	}
	if (c.From != "" && !alertPhone.MatchString(c.From)) || (c.To != "" && !alertPhone.MatchString(c.To)) {
		return errors.New("invalid_alert_phone")
	}
	return nil
}

type AlertStatus struct {
	ThresholdMB  int    `json:"threshold_mb"`
	SMSEnabled   bool   `json:"sms_enabled"`
	SMSAvailable bool   `json:"sms_available"`
	FromHint     string `json:"from_hint"`
	ToHint       string `json:"to_hint"`
	Delivery     string `json:"delivery"`
	Low          bool   `json:"low"`
	CheckedAt    string `json:"checked_at"`
	StorageError string `json:"storage_error,omitempty"`
}

type allowanceAlertState struct {
	Config     AlertConfig `json:"config"`
	Package    string      `json:"package,omitempty"`
	MB         uint64      `json:"mb"`
	CheckedAt  int64       `json:"checked_at"`
	Delivery   string      `json:"delivery"`
	RetryAt    int64       `json:"retry_at,omitempty"`
	Generation uint64      `json:"generation"`
}

func defaultAllowanceAlert() allowanceAlertState {
	return allowanceAlertState{Config: AlertConfig{ThresholdMB: 500}, Delivery: "none"}
}
func (a allowanceAlertState) valid(high int64) bool {
	if a.Config.Validate() != nil || a.Config.SMSEnabled && (a.Config.From == "" || a.Config.To == "") {
		return false
	}
	if a.CheckedAt < 0 || a.CheckedAt > high || (a.CheckedAt == 0) != (a.Package == "") || a.Package != "" && !regexpPackage.MatchString(a.Package) {
		return false
	}
	if a.RetryAt < 0 || a.RetryAt != 0 && a.Delivery != "pending" {
		return false
	}
	switch a.Delivery {
	case "pending":
		return a.Config.SMSEnabled && a.CheckedAt != 0 && a.MB <= uint64(a.Config.ThresholdMB)
	case "none", "failed", "unknown", "expired", "accepted":
		return true
	}
	return false
}
func (a *allowanceAlertState) expirePending() {
	if a.Delivery == "pending" {
		a.Delivery = "expired"
		a.RetryAt = 0
	}
}
func (a *allowanceAlertState) observe(now time.Time, pkg string, mb uint64) {
	threshold := uint64(a.Config.ThresholdMB)
	if a.Package != pkg || mb > threshold || !sameAlertDay(time.Unix(a.CheckedAt, 0), now) {
		a.expirePending()
	}
	// The automatic check is daily. Yesterday's value can establish a crossing
	// after midnight, but a gap of two calendar dates starts a new baseline.
	previousDay := now.In(vietnam).AddDate(0, 0, -1)
	prior := time.Unix(a.CheckedAt, 0)
	recent := sameAlertDay(prior, now) || sameAlertDay(prior, previousDay)
	if recent && a.Config.SMSEnabled && a.Package == pkg && a.MB > threshold && mb <= threshold {
		a.Generation++
		a.Delivery = "pending"
		a.RetryAt = 0
	}
	a.Package = pkg
	a.CheckedAt = now.Unix()
	a.MB = mb
}

// Seed comparison only. A later carrier observation must create the crossing.
func (s *allowanceState) primeAlert() {
	history := s.Summary.History
	if len(history) == 0 || s.Summary.LatestStatus != "ok" {
		return
	}
	last := history[len(history)-1]
	s.Alert.Package = last.Package
	s.Alert.MB = *last.RemainingMB
	s.Alert.CheckedAt = last.CheckedAt
}

func (t *AllowanceTracker) ConfigureAlert(c AlertConfig, smsAvailable bool) error {
	if err := c.Validate(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readOnly {
		return errors.New("allowance_history_unavailable")
	}
	old := t.state.Alert.Config
	if c.From == "" {
		c.From = old.From
	}
	if c.To == "" {
		c.To = old.To
	}
	if c.SMSEnabled && (!smsAvailable || c.From == "" || c.To == "") {
		return errors.New("alert_sms_unavailable")
	}
	if c == old {
		return nil
	}
	next := t.state
	next.Alert = allowanceAlertState{Config: c, Delivery: "none", Generation: next.Alert.Generation + 1}
	next.Summary = t.summary
	next.primeAlert()
	if !t.save(next) {
		return errors.New("allowance_history_unavailable")
	}
	return nil
}

func alertHint(phone string) string {
	if len(phone) < 4 {
		return ""
	}
	return "••••" + phone[len(phone)-4:]
}
func (t *AllowanceTracker) AlertStatus(smsAvailable bool) AlertStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.state.Alert
	s := AlertStatus{ThresholdMB: a.Config.ThresholdMB, SMSEnabled: a.Config.SMSEnabled, SMSAvailable: smsAvailable, FromHint: alertHint(a.Config.From), ToHint: alertHint(a.Config.To), Delivery: a.Delivery, StorageError: t.summary.HistoryError}
	now := time.Now()
	history := t.state.Summary.History
	if len(history) > 0 {
		last := history[len(history)-1]
		checked := time.Unix(last.CheckedAt, 0)
		s.CheckedAt = checked.UTC().Format(time.RFC3339)
		s.Low = !t.readOnly && t.summary.LatestStatus == "ok" && now.Unix() >= t.state.HighWater && sameAlertDay(checked, now) && *last.RemainingMB <= uint64(a.Config.ThresholdMB)
	}
	if s.Delivery == "pending" && now.Unix() >= a.CheckedAt && !sameAlertDay(time.Unix(a.CheckedAt, 0), now) {
		s.Delivery = "expired"
	}
	return s
}
func sameAlertDay(a, b time.Time) bool {
	return a.In(vietnam).Format("2006-01-02") == b.In(vietnam).Format("2006-01-02")
}

func (t *AllowanceTracker) DispatchAlert(ctx context.Context, now time.Time, send func(context.Context, string, string, string) error) {
	t.mu.Lock()
	next := t.state
	a := &next.Alert
	if t.readOnly || a.Delivery != "pending" {
		t.mu.Unlock()
		return
	}
	if !t.credible(now, true) {
		t.mu.Unlock()
		return
	}
	if !sameAlertDay(now, time.Unix(a.CheckedAt, 0)) || t.summary.LatestStatus != "ok" {
		a.expirePending()
		t.save(next)
		t.mu.Unlock()
		return
	}
	if now.Unix() < a.RetryAt || send == nil || ctx.Err() != nil {
		t.mu.Unlock()
		return
	}
	// A crash after this durable claim can leave provider acceptance unknown.
	a.Delivery = "unknown"
	a.RetryAt = 0
	claimed := t.save(next)
	t.mu.Unlock()
	if !claimed {
		return
	}
	err := send(ctx, a.Config.From, a.Config.To, fmt.Sprintf("Hotspot allowance: %d MB remaining on %s (threshold %d MB).", a.MB, a.Package, a.Config.ThresholdMB))
	t.mu.Lock()
	defer t.mu.Unlock()
	current := t.state
	if current.Alert.Generation != a.Generation || current.Alert.Delivery != "unknown" {
		return
	}
	if err == nil {
		current.Alert.Delivery = "accepted"
	} else if errors.Is(err, ErrAlertNotSent) {
		// The HTTP operation ran without the tracker lock. The carrier reading
		// or the owner's configuration may have changed since we claimed it.
		latest := current.Alert
		if t.summary.LatestStatus == "ok" && latest.Config.SMSEnabled && latest.Package == a.Package && latest.MB <= uint64(latest.Config.ThresholdMB) && sameAlertDay(time.Unix(latest.CheckedAt, 0), now) {
			current.Alert.Delivery = "pending"
			deadline := now.Add(15 * time.Minute)
			var limit *alertRetryAfter
			if errors.As(err, &limit) && limit.until.After(deadline) {
				deadline = limit.until
				// Round up to the next whole second in the durable Unix timestamp.
				if deadline.Nanosecond() != 0 {
					deadline = deadline.Truncate(time.Second).Add(time.Second)
				}
			}
			current.Alert.RetryAt = deadline.Unix()
		} else {
			current.Alert.Delivery = "expired"
		}
	} else if errors.Is(err, ErrAlertSMSRejected) {
		current.Alert.Delivery = "failed"
	} else {
		return
	}
	current.Summary = t.summary
	t.save(current)
}
