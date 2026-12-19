package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func alertReading(t *AllowanceTracker, now time.Time, pkg string, mb uint64) {
	t.record(now, true, fmt.Sprintf("Goi quy khach dang su dung:%s:%d MB;0.Quaylai", pkg, mb), "")
}

func TestAlertCrossingAndReboot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance")
	tr := NewAllowanceTracker(path)
	now := time.Now()
	cfg := AlertConfig{500, true, "+12025550111", "+12025550112"}
	if err := tr.ConfigureAlert(cfg, true); err != nil {
		t.Fatal(err)
	}
	calls := 0
	send := func(ctx context.Context, from, to, body string) error {
		calls++
		if from != cfg.From || to != cfg.To || !strings.Contains(body, "0 MB") {
			t.Fatal("unexpected message")
		}
		if NewAllowanceTracker(path).AlertStatus(true).Delivery != "unknown" {
			t.Fatal("in-flight claim missing")
		}
		return nil
	}
	alertReading(tr, now, "A", 0)
	if s := tr.AlertStatus(true); !s.Low || s.Delivery != "none" || strings.Contains(s.FromHint, "12025550") {
		t.Fatal(s)
	}
	alertReading(tr, now, "A", 501)
	tr = NewAllowanceTracker(path)
	alertReading(tr, now, "A", 0)
	tr.DispatchAlert(context.Background(), now, send)
	tr = NewAllowanceTracker(path)
	alertReading(tr, now, "A", 4)
	tr.DispatchAlert(context.Background(), now, send)
	if calls != 1 || tr.AlertStatus(true).Delivery != "accepted" {
		t.Fatal(calls, tr.AlertStatus(true))
	}
	alertReading(tr, now, "A", 501)
	alertReading(tr, now, "A", 4)
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { return errors.New("lost response") })
	tr.DispatchAlert(context.Background(), now, send)
	if calls != 1 || tr.AlertStatus(true).Delivery != "unknown" {
		t.Fatal(calls, tr.AlertStatus(true))
	}
}

func TestAlertExpiresAndDoesNotBridgePackages(t *testing.T) {
	tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
	now := time.Date(2026, 11, 18, 23, 59, 0, 0, vietnam)
	if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 501)
	alertReading(tr, now, "B", 500)
	if s := tr.AlertStatus(true); s.Delivery != "none" {
		t.Fatal(s)
	}
	alertReading(tr, now, "B", 501)
	alertReading(tr, now, "B", 500)
	tr.DispatchAlert(context.Background(), now.Add(time.Minute), func(context.Context, string, string, string) error { t.Fatal("stale alert"); return nil })
	if s := tr.AlertStatus(true); s.Delivery != "expired" {
		t.Fatal(s)
	}
}

func TestAlertConfigChangesCannotReplayAnObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance")
	tr := NewAllowanceTracker(path)
	now := time.Now()
	alertReading(tr, now, "A", 800)
	cfg := AlertConfig{500, true, "+12025550111", "+12025550112"}
	if err := tr.ConfigureAlert(cfg, false); err == nil {
		t.Fatal("enabled without provider")
	}
	if err := tr.ConfigureAlert(cfg, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 99)
	if s := tr.AlertStatus(true); !s.Low || s.Delivery != "pending" {
		t.Fatal(s)
	}
	alertReading(tr, now, "A", 800)
	alertReading(tr, now, "A", 99)
	if err := tr.ConfigureAlert(AlertConfig{ThresholdMB: 700, SMSEnabled: true}, true); err != nil {
		t.Fatal(err)
	}
	if s := tr.AlertStatus(true); !s.Low || s.Delivery != "none" {
		t.Fatal(s)
	}
	alertReading(tr, now, "A", 98)
	if s := NewAllowanceTracker(path).AlertStatus(true); s.FromHint != "••••0111" || !s.Low || s.Delivery != "none" {
		t.Fatal(s)
	}
}

func TestAlertRejectsFailedReadingsAndTerminalProviderRejection(t *testing.T) {
	tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
	now := time.Now()
	cfg := AlertConfig{500, true, "+12025550111", "+12025550112"}
	if err := tr.ConfigureAlert(cfg, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 501)
	tr.record(now, true, "", "ussd_failed")
	if s := tr.AlertStatus(true); s.Low || s.Delivery != "none" {
		t.Fatal(s)
	}
	alertReading(tr, now, "A", 500)
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { return ErrAlertSMSRejected })
	if s := tr.AlertStatus(true); s.Delivery != "failed" {
		t.Fatal(s)
	}
	alertReading(tr, now, "A", 501)
	alertReading(tr, now, "A", 500)
	tr.record(now, false, "", "")
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { t.Fatal("stale dispatch"); return nil })
	if s := tr.AlertStatus(true); s.Low || s.Delivery != "expired" {
		t.Fatal(s)
	}
}

func TestAlertFailsClosedOnClaimStorageError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allowance")
	tr := NewAllowanceTracker(path)
	now := time.Now()
	if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 900)
	alertReading(tr, now, "A", 90)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error {
		t.Fatal("sent without a durable claim")
		return nil
	})
	if s := tr.AlertStatus(true); s.StorageError == "" {
		t.Fatal(s)
	}
}

func TestAlertConcurrentDispatchAndOptOut(t *testing.T) {
	tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
	now := time.Now()
	if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 600)
	alertReading(tr, now, "A", 400)
	started := make(chan struct{})
	finish := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { close(started); <-finish; return nil })
	}()
	<-started
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { t.Fatal("duplicate"); return nil })
	if err := tr.ConfigureAlert(AlertConfig{ThresholdMB: 500}, false); err != nil {
		t.Fatal(err)
	}
	close(finish)
	<-done
	if s := tr.AlertStatus(false); s.SMSEnabled || s.Delivery != "none" {
		t.Fatal(s)
	}
}

func TestAlertMigratesLegacyHistoryWithoutNotifying(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance")
	now := time.Now()
	day := now.In(vietnam).Format("2006-01-02")
	legacy := fmt.Sprintf(`{"version":1,"high_water":%d,"satisfied_day":%q,"summary":{"enabled":true,"schedule":"09:00","timezone":"Asia/Ho_Chi_Minh","latest_status":"ok","latest_reply_at":%q,"history":[{"day":%q,"checked_at":%d,"package":"DATA","remaining_mb":3,"status":"ok"}]}}`, now.Unix(), day, now.UTC().Format(time.RFC3339), day, now.Unix())
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewAllowanceTracker(path)
	if s := tr.AlertStatus(true); s.StorageError != "" || s.ThresholdMB != 500 || s.Delivery != "none" || !s.Low {
		t.Fatal(s)
	}
	if len(tr.Status().History) != 1 {
		t.Fatal(tr.Status())
	}
	if err := tr.ConfigureAlert(AlertConfig{ThresholdMB: 20}, true); err != nil {
		t.Fatal(err)
	}
	loaded := NewAllowanceTracker(path)
	if loaded.AlertStatus(true).ThresholdMB != 20 || *loaded.Status().History[0].RemainingMB != 3 {
		t.Fatal(loaded.Status())
	}
}

func TestAlertPrimingRejectsOldOrUnconfirmedReadings(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		days   int
		failed bool
		want   string
	}{
		{"today", 0, false, "pending"}, {"yesterday", 1, false, "pending"}, {"older", 2, false, "none"}, {"failed", 0, true, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "allowance")
			tr := NewAllowanceTracker(path)
			before := now.AddDate(0, 0, -tc.days)
			alertReading(tr, before, "A", 800)
			if tc.failed {
				tr.record(now, true, "", "ussd_failed")
			}
			tr = NewAllowanceTracker(path)
			if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
				t.Fatal(err)
			}
			if tr.AlertStatus(true).Delivery != "none" {
				t.Fatal("historical alert")
			}
			alertReading(tr, now, "A", 500)
			if s := tr.AlertStatus(true); s.Delivery != tc.want || !s.Low {
				t.Fatal(s)
			}
		})
	}
}
func TestThresholdChangeImmediatelyReclassifiesConfirmedReading(t *testing.T) {
	tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
	now := time.Now()
	alertReading(tr, now, "A", 600)
	if s := tr.AlertStatus(false); s.Low {
		t.Fatal(s)
	}
	if err := tr.ConfigureAlert(AlertConfig{ThresholdMB: 700}, false); err != nil {
		t.Fatal(err)
	}
	if s := tr.AlertStatus(false); !s.Low || s.Delivery != "none" {
		t.Fatal(s)
	}
}

func TestAlertDefinitelyUnsentRetriesOnlyWhenDue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance")
	tr := NewAllowanceTracker(path)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, vietnam)
	cfg := AlertConfig{500, true, "+12025550111", "+12025550112"}
	if err := tr.ConfigureAlert(cfg, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 501)
	alertReading(tr, now, "A", 500)
	calls := 0
	send := func(context.Context, string, string, string) error {
		calls++
		if calls == 1 {
			return fmt.Errorf("dial: %w", ErrAlertNotSent)
		}
		return nil
	}
	tr.DispatchAlert(context.Background(), now, send)
	tr = NewAllowanceTracker(path)
	if s := tr.AlertStatus(true); tr.state.Alert.Delivery != "pending" || s.StorageError != "" {
		t.Fatal(s)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	alertTime := now.Add(14 * time.Minute)
	tr.DispatchAlert(context.Background(), alertTime, send)
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !os.SameFile(before, after) {
		t.Fatal("retried or wrote state during cooldown")
	}
	tr.DispatchAlert(context.Background(), now.Add(15*time.Minute), send)
	tr.DispatchAlert(context.Background(), now.Add(16*time.Minute), send)
	if calls != 2 || tr.AlertStatus(true).Delivery != "accepted" {
		t.Fatal(calls, tr.AlertStatus(true))
	}
}

func TestAlertDefinitelyUnsentExpiresOrCancels(t *testing.T) {
	for _, scenario := range []string{"midnight", "opt-out", "replenished", "intervening-failure"} {
		t.Run(scenario, func(t *testing.T) {
			tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
			now := time.Date(2026, 11, 18, 23, 50, 0, 0, vietnam)
			if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
				t.Fatal(err)
			}
			alertReading(tr, now, "A", 501)
			alertReading(tr, now, "A", 500)
			tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error {
				switch scenario {
				case "opt-out":
					if err := tr.ConfigureAlert(AlertConfig{ThresholdMB: 500}, false); err != nil {
						t.Fatal(err)
					}
				case "replenished":
					alertReading(tr, now, "A", 600)
				case "intervening-failure":
					tr.record(now, true, "", "failed")
				}
				return ErrAlertNotSent
			})
			if scenario != "midnight" && tr.state.Alert.Delivery == "pending" {
				t.Fatal("restored obsolete alert")
			}
			tr.DispatchAlert(context.Background(), now.Add(15*time.Minute), func(context.Context, string, string, string) error { t.Fatal("stale retry"); return nil })
			if scenario == "midnight" && tr.state.Alert.Delivery != "expired" {
				t.Fatal(tr.AlertStatus(true))
			}
		})
	}
}

func TestRateLimitBeyondMidnightExpiresWithoutSending(t *testing.T) {
	tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
	now := time.Date(2026, 11, 18, 23, 40, 0, 0, vietnam)
	if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
		t.Fatal(err)
	}
	alertReading(tr, now, "A", 800)
	alertReading(tr, now, "A", 50)
	tr.DispatchAlert(context.Background(), now, func(context.Context, string, string, string) error { return &alertRetryAfter{now.Add(time.Hour)} })
	tr = NewAllowanceTracker(tr.path)
	fail := func(context.Context, string, string, string) error {
		t.Fatal("sent rate-limited or expired alert")
		return nil
	}
	tr.DispatchAlert(context.Background(), now.Add(15*time.Minute), fail)
	if tr.state.Alert.Delivery != "pending" {
		t.Fatal(tr.state.Alert.Delivery)
	}
	tr.DispatchAlert(context.Background(), now.Add(20*time.Minute), fail)
	if tr.state.Alert.Delivery != "expired" {
		t.Fatal(tr.state.Alert.Delivery)
	}
}
