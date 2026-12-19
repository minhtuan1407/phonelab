package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab/ufi-router/internal/platform"
)

type serviceBackend struct {
	mu                sync.Mutex
	current           Config
	applies, restores int
	pause             <-chan struct{}
}

func (b *serviceBackend) Snapshot(context.Context) (Checkpoint, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Checkpoint{Config: b.current}, nil
}
func (b *serviceBackend) Apply(ctx context.Context, c Config) error {
	if b.pause != nil {
		select {
		case <-b.pause:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.applies++
	b.current = c
	return nil
}
func (b *serviceBackend) Verify(context.Context, Config) error { return nil }
func (b *serviceBackend) Restore(_ context.Context, cp Checkpoint) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restores++
	b.current = cp.Config
	return nil
}

type serviceCommands struct {
	mu      sync.Mutex
	calls   int
	active  bool
	enabled bool
	log     string
}

func (r *serviceCommands) Run(_ context.Context, program string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if program == "/usr/bin/journalctl" {
		return []byte(r.log), nil
	}
	if program == "/usr/bin/systemd-run" {
		return nil, nil
	}
	joined := strings.Join(args, " ")
	if joined == "connection modify id ufi-cellular connection.autoconnect yes" {
		r.enabled = true
	}
	if joined == "connection modify id ufi-cellular connection.autoconnect no" {
		r.enabled = false
	}
	if joined == "-g connection.id,connection.autoconnect connection show id ufi-cellular" {
		value := "no"
		if r.enabled {
			value = "yes"
		}
		return []byte("ufi-cellular\n" + value + "\n"), nil
	}
	if strings.Contains(joined, "connection up ufi-cellular") {
		r.active = true
	}
	if strings.Contains(joined, "connection down ufi-cellular") {
		r.active = false
	}
	if strings.Contains(joined, "--active") {
		if r.active {
			return []byte("ufi-cellular\n"), nil
		}
		return nil, nil
	}
	return nil, nil
}

type serviceSource struct{ now func() time.Time }

func (s serviceSource) Collect(context.Context) platform.Snapshot {
	return platform.Snapshot{ObservedAt: s.now(), BootID: "fixture-boot"}
}

func newServiceFixture(t *testing.T) (*Service, *serviceBackend, *serviceCommands, *memoryStore, *atomic.Int64) {
	t.Helper()
	clock := new(atomic.Int64)
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	b := &serviceBackend{current: initialConfig()}
	r := &serviceCommands{}
	store := &memoryStore{}
	manager := NewManager(b, store, now)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewService(ServiceOptions{Backend: b, Runner: r, Source: serviceSource{now}, Manager: manager, Now: now, Services: platform.NewHostServices(root, r)})
	ctx, cancel := context.WithCancel(context.Background())
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); s.Close() })
	return s, b, r, store, clock
}

func awaitOperation(t *testing.T, s *Service, id string) Operation {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		status, _ := s.Status(context.Background())
		for _, op := range status.Operations {
			if op.ID == id && (op.State == "completed" || op.State == "failed") {
				return op
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("operation did not finish")
	return Operation{}
}

func TestHelperRejectsUnsupportedActionBeforeCommands(t *testing.T) {
	s, _, r, _, _ := newServiceFixture(t)
	if _, err := s.Submit(context.Background(), Action{Kind: "exec"}); err == nil {
		t.Fatal("arbitrary command accepted")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls != 0 {
		t.Fatal("unsupported action reached executor")
	}
}

func TestHelperTimerRollsBackWithoutWebProcess(t *testing.T) {
	s, b, _, _, clock := newServiceFixture(t)
	c := changedConfig()
	op, err := s.Submit(context.Background(), Action{Kind: "settings", Config: &c})
	if err != nil || op.State != "queued" {
		t.Fatalf("%+v %v", op, err)
	}
	finished := awaitOperation(t, s, op.ID)
	if finished.Result != "pending_confirmation" {
		t.Fatalf("%+v", finished)
	}
	clock.Add(int64(91 * time.Second))
	end := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(end) {
		status, _ := s.Status(context.Background())
		if status.SettingsChange.State == "rolled_back" {
			b.mu.Lock()
			defer b.mu.Unlock()
			if !b.current.Equal(initialConfig()) {
				t.Fatal("wrong rollback target")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("helper depended on browser to run rollback")
}

func TestHelperSerializesMutations(t *testing.T) {
	s, b, _, _, _ := newServiceFixture(t)
	gate := make(chan struct{})
	b.pause = gate
	c := changedConfig()
	op, err := s.Submit(context.Background(), Action{Kind: "settings", Config: &c})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Submit(context.Background(), Action{Kind: "reboot"}); !errors.Is(err, ErrBusy) {
		t.Fatal("concurrent reboot accepted")
	}
	close(gate)
	awaitOperation(t, s, op.ID)
}

func TestDataConnectionResultsUseControllerReadback(t *testing.T) {
	s, _, r, _, _ := newServiceFixture(t)
	for _, kind := range []string{"cellular_connect", "cellular_disconnect"} {
		op, err := s.Submit(context.Background(), Action{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		result := awaitOperation(t, s, op.ID)
		if result.State != "completed" {
			t.Fatalf("%+v", result)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active {
		t.Fatal("disconnect result disagrees with controller")
	}
}

func TestRebootAcknowledgesSchedulingOnly(t *testing.T) {
	s, _, _, _, _ := newServiceFixture(t)
	op, err := s.Submit(context.Background(), Action{Kind: "reboot"})
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitOperation(t, s, op.ID)
	if finished.Result != "reboot_scheduled" {
		t.Fatal("claimed actual reboot before observing a new boot")
	}
}

func TestHelperLogsRemoveSecretsAndIdentifiers(t *testing.T) {
	s, _, r, _, _ := newServiceFixture(t)
	r.log = "ordinary healthy message\nvalue fixture-wifi-secret\npassword=unknown-sensitive-value\nIMEI: fixture-identity\n"
	report, err := s.Logs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.Text, "ordinary healthy message") || strings.Contains(report.Text, "fixture-wifi-secret") || strings.Contains(report.Text, "unknown-sensitive-value") || strings.Contains(report.Text, "fixture-identity") {
		t.Fatal("sensitive log data escaped")
	}
}

func TestPendingChangeBlocksDataAndReboot(t *testing.T) {
	s, _, _, _, _ := newServiceFixture(t)
	c := changedConfig()
	op, _ := s.Submit(context.Background(), Action{Kind: "settings", Config: &c})
	awaitOperation(t, s, op.ID)
	for _, kind := range []string{"cellular_connect", "reboot"} {
		if _, err := s.Submit(context.Background(), Action{Kind: kind}); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatal("action accepted during unconfirmed settings")
		}
	}
}
