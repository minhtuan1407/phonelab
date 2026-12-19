package control

import (
	"context"
	"errors"
	"testing"
	"time"
)

type coldFake struct {
	fakeBackend
	running              Config
	boot                 string
	stages, restarts     int
	stageErr, restartErr error
	bootVerifyErr        error
	beforeStage          func()
}

func (b *coldFake) Stage(_ context.Context, c Config) error {
	if b.beforeStage != nil {
		b.beforeStage()
	}
	b.stages++
	b.current = c
	return b.stageErr
}
func (b *coldFake) RestoreSaved(_ context.Context, c Checkpoint) error {
	b.restores++
	if b.restoreErr == nil {
		b.current = c.Config
	}
	return b.restoreErr
}
func (b *coldFake) BootID() (string, error)       { return b.boot, nil }
func (b *coldFake) Restart(context.Context) error { b.restarts++; return b.restartErr }
func (b *coldFake) Verify(_ context.Context, c Config) error {
	if b.verifyErr != nil {
		return b.verifyErr
	}
	if !b.running.Equal(c) {
		return errors.New("association_or_dhcp_mismatch")
	}
	return nil
}
func (b *coldFake) VerifyAfterBoot(ctx context.Context, c Config) error {
	if b.bootVerifyErr != nil {
		return b.bootVerifyErr
	}
	return b.Verify(ctx, c)
}

func coldSetup() (*Manager, *coldFake, *memoryStore, *time.Time) {
	now := time.Unix(1700000000, 0)
	b := &coldFake{fakeBackend: fakeBackend{current: initialConfig()}, running: initialConfig(), boot: "11111111-1111-4111-8111-111111111111"}
	s := &memoryStore{}
	return NewManager(b, s, func() time.Time { return now }), b, s, &now
}
func coldActivate(t *testing.T, m *Manager, b *coldFake, c Config) {
	t.Helper()
	if _, err := m.Propose(context.Background(), c, testID); err != nil {
		t.Fatal(err)
	}
	b.boot = "22222222-2222-4222-8222-222222222222"
	b.running = c
	out, err := m.Recover(context.Background())
	if err != nil || out.State != "pending_confirmation" {
		t.Fatal("cold activation did not reach confirmation", out.State, err)
	}
}

func TestColdStageKeepsRadioAndCheckpointAcrossHelperRestart(t *testing.T) {
	m, b, s, now := coldSetup()
	b.beforeStage = func() {
		if s.pending == nil {
			t.Fatal("no durable before-state before profile write")
		}
	}
	out, err := m.Propose(context.Background(), desiredClient(), testID)
	if err != nil || out.State != "pending_restart" || b.applies != 0 || b.restarts != 0 || b.running.WiFiClient.Enabled {
		t.Fatal("Wi-Fi was activated before a deliberate restart", out.State, err)
	}
	replacement := NewManager(b, s, func() time.Time { return *now })
	out, err = replacement.Recover(context.Background())
	if err != nil || out.State != "pending_restart" || b.restores != 0 || s.pending == nil {
		t.Fatal("helper restart discarded staged Wi-Fi", out.State, err)
	}
}

func TestColdBootReadbackAndConfirmationCommitClient(t *testing.T) {
	m, b, s, _ := coldSetup()
	coldActivate(t, m, b, desiredClient())
	if m.Status().RemainingSeconds != 90 {
		t.Fatal("cold startup lost confirmation deadline")
	}
	out, err := m.Confirm(context.Background(), testID)
	if err != nil || out.State != "confirmed" || s.pending != nil || b.restarts != 0 {
		t.Fatal("verified client did not commit", out.State, err)
	}
}

func TestColdTimeoutRestartsRollbackOnceAndVerifiesTheNextBoot(t *testing.T) {
	m, b, s, now := coldSetup()
	coldActivate(t, m, b, desiredClient())
	*now = now.Add(91 * time.Second)
	out, err := m.CheckTimeout(context.Background())
	if err != nil || out.State != "restart_restoring" || b.restarts != 1 || s.pending == nil || !b.current.Equal(initialConfig()) {
		t.Fatal("cold rollback was not staged", out.State, err)
	}
	for range 4 {
		m.CheckTimeout(context.Background())
	}
	if b.restarts != 1 {
		t.Fatal("cold rollback entered a restart loop")
	}
	b.boot = "33333333-3333-4333-8333-333333333333"
	b.running = initialConfig()
	out, err = m.Recover(context.Background())
	if err != nil || out.State != "rolled_back" || s.pending != nil {
		t.Fatal("rollback was not verified on the next boot", out.State, err)
	}
}

func TestColdFailedDHCPQueuesOneRollbackAndRetainsItsCheckpoint(t *testing.T) {
	m, b, s, _ := coldSetup()
	if _, err := m.Propose(context.Background(), desiredClient(), testID); err != nil {
		t.Fatal(err)
	}
	b.boot = "22222222-2222-4222-8222-222222222222"
	b.running = desiredClient()
	b.verifyErr = errors.New("DHCP address missing")
	out, err := m.Recover(context.Background())
	if err == nil || out.State != "restart_restoring" || b.restarts != 1 || s.pending == nil {
		t.Fatal("failed association was accepted or lost its recovery", out.State, err)
	}
	replacement := NewManager(b, s, nil)
	if _, err = replacement.Recover(context.Background()); err == nil {
		t.Fatal("same-boot recovery restart was mistaken for completion")
	}
	if b.restarts != 1 {
		t.Fatal("helper restart repeated an automatic recovery reboot")
	}
}

func TestColdCancelBeforeRestartRestoresWithoutReboot(t *testing.T) {
	m, b, s, _ := coldSetup()
	m.Propose(context.Background(), desiredClient(), testID)
	out, err := m.Cancel(context.Background(), testID)
	if err != nil || out.State != "rolled_back" || s.pending != nil || b.restarts != 0 || !b.current.Equal(initialConfig()) {
		t.Fatal("cancelling staged settings required a restart", out.State, err)
	}
}

func TestColdRestartFailureRemainsVisibleAndDoesNotRetry(t *testing.T) {
	m, b, s, now := coldSetup()
	coldActivate(t, m, b, desiredClient())
	b.restartErr = errors.New("restart denied")
	*now = now.Add(91 * time.Second)
	out, err := m.CheckTimeout(context.Background())
	if err == nil || out.State != "recovery_failed" || s.pending == nil {
		t.Fatal("restart rejection was reported as restored", out.State, err)
	}
	for range 4 {
		*now = now.Add(time.Hour)
		m.CheckTimeout(context.Background())
	}
	if b.restarts != 1 {
		t.Fatal("failed reboot was automatically retried")
	}
}

func TestColdClientPasswordRetainedOnlyForTheSameSSID(t *testing.T) {
	for _, same := range []bool{true, false} {
		m, b, s, _ := coldSetup()
		b.current = desiredClient()
		b.running = b.current
		c := b.current
		c.WiFiClient.Password = ""
		c.WiFi.Channel = 6
		if !same {
			c.WiFiClient.SSID = "Another network"
		}
		_, err := m.Propose(context.Background(), c, testID)
		if same {
			if err != nil || b.current.WiFiClient.Password != "fixture-client-secret" {
				t.Fatal("same network lost its saved passphrase", err)
			}
		} else if err == nil || b.stages != 0 || s.pending != nil {
			t.Fatal("changed SSID reused an unrelated passphrase")
		}
	}
}

func TestColdProfileWriteFailureRestoresWithoutTouchingRadio(t *testing.T) {
	m, b, s, _ := coldSetup()
	b.stageErr = errors.New("storage failure")
	out, err := m.Propose(context.Background(), desiredClient(), testID)
	if err == nil || out.State != "rolled_back" || !b.current.Equal(initialConfig()) || b.restarts != 0 || s.pending != nil || b.applies != 0 {
		t.Fatal("failed staging left partial settings or activated the live radio", out.State, err)
	}
}

func TestInterruptedColdStageRestoresFilesBeforeAdvertisingRestart(t *testing.T) {
	for _, partial := range []bool{false, true} {
		m, b, s, _ := coldSetup()
		b.beforeStage = func() {
			if partial {
				b.current = desiredClient()
			}
			panic("simulate process interruption during staging")
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("interruption fixture did not execute")
				}
			}()
			m.Propose(context.Background(), desiredClient(), testID)
		}()
		replacement := NewManager(b, s, nil)
		out, err := replacement.Recover(context.Background())
		if err != nil || out.State != "rolled_back" || s.pending != nil || !b.current.Equal(initialConfig()) || b.restarts != 0 {
			t.Fatal("incomplete staging was advertised as ready or touched the radio", out.State, err)
		}
	}
}

func TestCompletedStageRequiresMatchingSavedFilesAfterHelperRestart(t *testing.T) {
	m, b, s, _ := coldSetup()
	if _, err := m.Propose(context.Background(), desiredClient(), testID); err != nil {
		t.Fatal(err)
	}
	b.current = initialConfig()
	out, err := NewManager(b, s, nil).Recover(context.Background())
	if err != nil || out.State != "rolled_back" || s.pending != nil || b.restarts != 0 {
		t.Fatal("missing staged files were advertised as ready", out.State, err)
	}
}

func TestLegacyWiFiCheckpointUsesColdRecovery(t *testing.T) {
	m, b, s, _ := coldSetup()
	c := changedConfig()
	b.current = c
	b.running = c
	s.pending = &Pending{ID: testID, Before: Checkpoint{Config: initialConfig()}, Desired: c}
	out, err := m.Recover(context.Background())
	if err != nil || out.State != "restart_restoring" || b.restarts != 1 || !b.running.Equal(c) {
		t.Fatal("legacy Wi-Fi recovery did not use a bounded cold restart", out.State, err)
	}
}

func TestColdConfirmationRechecksBootPolicy(t *testing.T) {
	m, b, s, _ := coldSetup()
	coldActivate(t, m, b, desiredClient())
	b.bootVerifyErr = errors.New("hotspot_dns_generation_unverified")
	out, err := m.Confirm(context.Background(), testID)
	if err == nil || out.State == "confirmed" || s.pending == nil {
		t.Fatal("confirmation ignored lost startup proof", out, err)
	}
}

func TestColdRestorationOnSameBootRequiresBootPolicy(t *testing.T) {
	m, b, s, now := coldSetup()
	coldActivate(t, m, b, desiredClient())
	*now = now.Add(91 * time.Second)
	if _, err := m.CheckTimeout(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Generic runtime readback cannot distinguish generated DNS from metadata.
	b.running = initialConfig()
	b.bootVerifyErr = errors.New("hotspot_dns_policy_unverified")
	out, err := NewManager(b, s, nil).Recover(context.Background())
	if err == nil || out.State != "recovery_failed" || s.pending == nil || b.restarts != 1 {
		t.Fatal("restoration claimed stale runtime policy", out, err)
	}
}

func TestColdInterruptedStagedRestorationKeepsLegacyCancellation(t *testing.T) {
	m, b, s, _ := coldSetup()
	if _, err := m.Propose(context.Background(), desiredClient(), testID); err != nil {
		t.Fatal(err)
	}
	b.restoreErr = errors.New("temporary storage error")
	if _, err := m.Cancel(context.Background(), testID); err == nil {
		t.Fatal("fixture restoration unexpectedly succeeded")
	}
	b.restoreErr = nil
	b.bootVerifyErr = errors.New("no legacy receipt")
	out, err := NewManager(b, s, nil).Recover(context.Background())
	if err != nil || out.State != "rolled_back" || s.pending != nil || b.restarts != 0 {
		t.Fatal("staged cancellation required cold generation", out, err)
	}
}
