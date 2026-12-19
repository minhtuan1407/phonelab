package control

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab/ufi-router/internal/platform"
)

type travelTestProvider struct{ calls atomic.Int32 }

func (*travelTestProvider) Available() bool { return true }
func (p *travelTestProvider) Explain(context.Context, ConnectionReport) (string, error) {
	p.calls.Add(1)
	return "The cellular test succeeded.", nil
}
func (*travelTestProvider) SendSMS(context.Context, string, string, string) error {
	return errors.New("unexpected SMS")
}

func TestTravelOperationsUseOnlySelectedReport(t *testing.T) {
	backend := &serviceBackend{current: initialConfig()}
	release := make(chan struct{})
	provider := &travelTestProvider{}
	s := NewService(ServiceOptions{Backend: backend, Runner: &serviceCommands{}, Manager: NewManager(backend, &memoryStore{}, nil), Source: serviceSource{time.Now}, Telnyx: provider,
		Probe: func(ctx context.Context, _ platform.Snapshot) ConnectionReport {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return ConnectionReport{Uplink: "cellular"}
		}, Allowance: NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance.json"))})
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	status, _ := s.Status(ctx)
	if status.ConnectionCheck != nil || status.AllowanceAlert == nil || status.AllowanceAlert.ThresholdMB != 500 || !status.TelnyxAvailable {
		t.Fatal("unexpected initial travel state")
	}
	check, err := s.Submit(ctx, Action{Kind: "connection_check"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Submit(ctx, Action{Kind: "connection_check"}); !errors.Is(err, ErrBusy) {
		t.Fatal("overlapping probe")
	}
	status, _ = s.Status(ctx)
	if status.Busy || status.ConnectionTask != "connection_check" {
		t.Fatal("read-only job blocked router controls")
	}
	close(release)
	if awaitOperation(t, s, check.ID).State != "completed" {
		t.Fatal("probe failed")
	}
	if _, err = s.Submit(ctx, Action{Kind: "connection_explain", CheckID: strings.Repeat("a", 32)}); err == nil {
		t.Fatal("stale report accepted")
	}
	explain, err := s.Submit(ctx, Action{Kind: "connection_explain", CheckID: check.ID})
	if err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, s, explain.ID)
	status, _ = s.Status(ctx)
	if status.ConnectionCheck.ID != check.ID || status.ConnectionCheck.Explanation == "" || provider.calls.Load() != 1 {
		t.Fatal("explanation lost or duplicated")
	}
	repeat, err := s.Submit(ctx, Action{Kind: "connection_explain", CheckID: check.ID})
	if err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, s, repeat.ID)
	if provider.calls.Load() != 1 {
		t.Fatal("an already explained report charged twice")
	}
	settings, err := s.Submit(ctx, Action{Kind: "alert_settings", Alert: &AlertConfig{ThresholdMB: 321}})
	if err != nil || awaitOperation(t, s, settings.ID).State != "completed" {
		t.Fatal("settings action failed", err)
	}
	status, _ = s.Status(ctx)
	if status.AllowanceAlert.ThresholdMB != 321 {
		t.Fatal("saved threshold not published")
	}
}

func TestTravelRejectsMismatchedActionFields(t *testing.T) {
	for _, a := range []Action{
		{Kind: "reboot", Alert: &AlertConfig{ThresholdMB: 500}},
		{Kind: "cellular_balance", CheckID: strings.Repeat("a", 32)},
		{Kind: "connection_check", Config: &Config{}},
		{Kind: "connection_explain", CheckID: "broken"},
		{Kind: "alert_settings", Alert: &AlertConfig{ThresholdMB: -1}},
	} {
		if ValidateAction(a) == nil {
			t.Fatalf("accepted mismatched action %q", a.Kind)
		}
	}
}

type trustedTravelSource struct{}

func (trustedTravelSource) Collect(context.Context) platform.Snapshot {
	return platform.Snapshot{ObservedAt: time.Now(), ClockSynced: true}
}

type travelTestMessaging struct {
	travelTestProvider
	sent atomic.Int32
}

func (p *travelTestMessaging) SendSMS(context.Context, string, string, string) error {
	p.sent.Add(1)
	return nil
}

func TestTravelFreshCarrierCrossingDispatchesWithoutAConnectedBrowser(t *testing.T) {
	runner := &allowanceRunner{t: t, timeout: 150 * time.Second}
	for _, value := range []string{"650", "450", "400"} {
		runner.steps = append(runner.steps, allowanceStatus(idleAllowance), allowanceInitiate([]byte("USSD session initiated; new reply from network: 'Goi quy khach dang su dung:TEST:"+value+" MB;0.Quaylai'"), nil), allowanceModemStatus(idleAllowance))
	}
	backend := &serviceBackend{current: initialConfig()}
	provider := &travelTestMessaging{}
	tracker := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance.json"))
	s := NewService(ServiceOptions{Backend: backend, Runner: runner, Manager: NewManager(backend, &memoryStore{}, nil), Source: trustedTravelSource{}, Telnyx: provider, Allowance: tracker})
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	sendAction := func(a Action) {
		t.Helper()
		op, err := s.Submit(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if done := awaitOperation(t, s, op.ID); done.State != "completed" {
			t.Fatalf("operation failed %s", done.ErrorCode)
		}
	}
	sendAction(Action{Kind: "alert_settings", Alert: &AlertConfig{ThresholdMB: 500, SMSEnabled: true, From: "+12025550101", To: "+12025550102"}})
	for i := 0; i < 3; i++ {
		sendAction(Action{Kind: "cellular_balance"})
	}
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		status, err := s.Status(ctx)
		if err == nil && status.AllowanceAlert.Delivery == "accepted" && status.AllowanceAlert.Low {
			if provider.sent.Load() != 1 {
				t.Fatal("duplicate provider call")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background SMS never reached accepted for the verified crossing")
}

func TestTravelCellularSnapshotOnlyClaimsFreshVerifiedCellularProbe(t *testing.T) {
	s, _, _, _, clock := newServiceFixture(t)
	online := true
	at := time.Unix(0, clock.Load()).UTC()
	s.mu.Lock()
	s.snapshot = platform.Snapshot{ObservedAt: at, ClockSynced: true, WiFi: platform.WiFiStatus{Mode: "AP"}, Cellular: platform.CellularStatus{DataConnected: &online, Internet: "not_tested"}}
	s.connectionReport = &ConnectionReport{ClockSynced: true, Uplink: "cellular", HTTPS: ConnectionProbe{State: "pass", At: at}}
	s.mu.Unlock()
	get := func() string { st, _ := s.Status(context.Background()); return st.Snapshot.Cellular.Internet }
	if get() != "verified" {
		t.Fatal("fresh cellular HTTPS pass missing from session status")
	}
	clock.Add(int64(5 * time.Minute))
	if get() != "not_tested" {
		t.Fatal("stale cellular probe still claims live internet")
	}
}
