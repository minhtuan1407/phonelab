package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testID = "aabbccddeeff00112233445566778899"

func initialConfig() Config {
	return Config{Version: 1, WiFi: WiFi{SSID: "UFI-Test", Password: "fixture-wifi-secret", Channel: 1}, Cellular: Cellular{AutoConfig: true}}
}

type memoryStore struct {
	pending           *Pending
	saveErr, clearErr error
}

func (s *memoryStore) Save(p Pending) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.pending = &p
	return nil
}
func (s *memoryStore) Load() (*Pending, error) { return s.pending, nil }
func (s *memoryStore) Clear() error {
	if s.clearErr != nil {
		return s.clearErr
	}
	s.pending = nil
	return nil
}

type fakeBackend struct {
	current                         Config
	applies, restores               int
	applyErr, verifyErr, restoreErr error
	beforeApply                     func()
}

func (b *fakeBackend) Snapshot(context.Context) (Checkpoint, error) {
	return Checkpoint{Config: b.current, Profiles: map[string][]byte{"wifi": []byte("fixture-old-profile")}}, nil
}
func (b *fakeBackend) Apply(_ context.Context, c Config) error {
	if b.beforeApply != nil {
		b.beforeApply()
	}
	b.applies++
	b.current = c
	return b.applyErr
}
func (b *fakeBackend) Verify(context.Context, Config) error { return b.verifyErr }
func (b *fakeBackend) Restore(ctx context.Context, old Checkpoint) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.restores++
	if b.restoreErr == nil {
		b.current = old.Config
	}
	return b.restoreErr
}

func setup(t *testing.T) (*Manager, *fakeBackend, *memoryStore, *time.Time) {
	t.Helper()
	now := time.Unix(1700000000, 0)
	b := &fakeBackend{current: initialConfig()}
	s := &memoryStore{}
	return NewManager(b, s, func() time.Time { return now }), b, s, &now
}

func changedConfig() Config { c := initialConfig(); c.WiFi.SSID = "Changed Wi-Fi"; return c }

func TestRejectInvalidConfigurationBeforeControllerCalls(t *testing.T) {
	cases := []func(*Config){
		func(c *Config) { c.Version = 2 }, func(c *Config) { c.WiFi.SSID = "" },
		func(c *Config) { c.WiFi.SSID = strings.Repeat("a", 33) }, func(c *Config) { c.WiFi.SSID = "bad\nname" },
		func(c *Config) { c.WiFi.Password = "short" }, func(c *Config) { c.WiFi.Password = "passwordé" },
		func(c *Config) { c.WiFi.Channel = 12 }, func(c *Config) { c.WiFi.Channel = 0 },
		func(c *Config) { c.Cellular.AutoConfig = false; c.Cellular.APN = "$(touch /tmp/unsafe)" },
		func(c *Config) { c.Cellular.AutoConfig = false; c.Cellular.APN = "" },
		func(c *Config) { c.Cellular.Username = "bad\nvalue" },
	}
	for i, mutate := range cases {
		m, b, _, _ := setup(t)
		c := changedConfig()
		mutate(&c)
		if _, err := m.Propose(context.Background(), c, testID); err == nil {
			t.Errorf("case %d accepted", i)
		}
		if b.applies != 0 || b.restores != 0 {
			t.Fatalf("case %d touched controller", i)
		}
	}
}

func TestDurableCheckpointPrecedesAnyMutation(t *testing.T) {
	m, b, s, _ := setup(t)
	b.beforeApply = func() {
		if s.pending == nil || s.pending.Before.Config.WiFi.SSID != "UFI-Test" {
			t.Fatal("missing original checkpoint")
		}
	}
	out, err := m.Propose(context.Background(), changedConfig(), testID)
	if err != nil || out.State != "pending_confirmation" || out.RemainingSeconds != 90 {
		t.Fatalf("%+v %v", out, err)
	}
	if s.pending == nil {
		t.Fatal("checkpoint removed before confirmation")
	}
}

func TestTimeoutRestoresWithoutBrowserAndClearsMarker(t *testing.T) {
	m, b, s, now := setup(t)
	_, err := m.Propose(context.Background(), changedConfig(), testID)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(89 * time.Second)
	m.CheckTimeout(context.Background())
	if b.restores != 0 {
		t.Fatal("early rollback")
	}
	*now = now.Add(time.Second)
	out, err := m.CheckTimeout(context.Background())
	if err != nil || out.State != "rolled_back" || b.current.WiFi.SSID != "UFI-Test" || s.pending != nil {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestConfirmationRequiresRightIDAndFreshReadback(t *testing.T) {
	m, b, s, _ := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	if _, err := m.Confirm(context.Background(), strings.Repeat("b", 32)); err == nil {
		t.Fatal("wrong id accepted")
	}
	b.verifyErr = errors.New("controller mismatch")
	out, err := m.Confirm(context.Background(), testID)
	if err == nil || out.State != "rolled_back" || b.restores != 1 || s.pending != nil {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestConfirmedConfigurationRemains(t *testing.T) {
	m, b, s, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	out, err := m.Confirm(context.Background(), testID)
	if err != nil || out.State != "confirmed" || s.pending != nil {
		t.Fatalf("%+v %v", out, err)
	}
	*now = now.Add(5 * time.Minute)
	m.CheckTimeout(context.Background())
	if b.restores != 0 || b.current.WiFi.SSID != "Changed Wi-Fi" {
		t.Fatal("confirmed settings rolled back")
	}
}

func TestLateConfirmationRollsBack(t *testing.T) {
	m, b, _, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	*now = now.Add(91 * time.Second)
	out, err := m.Confirm(context.Background(), testID)
	if err == nil || out.State != "rolled_back" || b.restores != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestHelperRestartRestoresUnconfirmedSettings(t *testing.T) {
	m, b, s, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	newManager := NewManager(b, s, func() time.Time { return *now })
	out, err := newManager.Recover(context.Background())
	if err != nil || out.State != "rolled_back" || s.pending != nil || !b.current.Equal(initialConfig()) {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestUnrecoveredMarkerCannotBeOverwritten(t *testing.T) {
	m, b, s, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	newManager := NewManager(b, s, func() time.Time { return *now })
	if _, err := newManager.Propose(context.Background(), changedConfig(), strings.Repeat("b", 32)); err == nil {
		t.Fatal("pending checkpoint overwritten")
	}
	if b.applies != 1 {
		t.Fatal("second mutation")
	}
}

func TestControllerFailureRestoresOriginalAndHidesSecrets(t *testing.T) {
	for _, readback := range []bool{false, true} {
		m, b, s, _ := setup(t)
		sensitive := errors.New("controller rejected fixture-wifi-secret")
		if readback {
			b.verifyErr = sensitive
		} else {
			b.applyErr = sensitive
		}
		out, err := m.Propose(context.Background(), changedConfig(), testID)
		data, _ := json.Marshal(out)
		if err == nil || out.State != "rolled_back" || b.restores != 1 || s.pending != nil || strings.Contains(string(data), "fixture-wifi-secret") || strings.Contains(err.Error(), "fixture-wifi-secret") {
			t.Fatalf("unsafe result %+v %v", out, err)
		}
	}
}

func TestPersistenceFailureNeverChangesNetwork(t *testing.T) {
	m, b, s, _ := setup(t)
	s.saveErr = syscall.ENOSPC
	out, err := m.Propose(context.Background(), changedConfig(), testID)
	if err == nil || out.State != "failed" || b.applies != 0 || b.restores != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestFailedRollbackRetainsCheckpointAndBlocksNewSettings(t *testing.T) {
	m, b, s, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	b.restoreErr = errors.New("device unavailable")
	*now = now.Add(91 * time.Second)
	out, err := m.CheckTimeout(context.Background())
	if err == nil || out.State != "recovery_failed" || s.pending == nil {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err = m.Propose(context.Background(), initialConfig(), strings.Repeat("b", 32)); err == nil {
		t.Fatal("allowed mutation during recovery")
	}
}

func TestRecoveryRetryKeepsOriginalTimeoutReason(t *testing.T) {
	m, b, _, now := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	b.restoreErr = errors.New("temporary driver failure")
	*now = now.Add(91 * time.Second)
	m.CheckTimeout(context.Background())
	b.restoreErr = nil
	*now = now.Add(6 * time.Second)
	out, err := m.CheckTimeout(context.Background())
	if err != nil || out.State != "rolled_back" || out.ErrorCode != "confirmation_timeout" {
		t.Fatalf("original cause lost: %+v %v", out, err)
	}
}

func TestCommitPersistenceFailureRollsBack(t *testing.T) {
	m, b, s, _ := setup(t)
	m.Propose(context.Background(), changedConfig(), testID)
	s.clearErr = errors.New("sync failed")
	out, err := m.Confirm(context.Background(), testID)
	if err == nil || out.State != "recovery_failed" || !b.current.Equal(initialConfig()) || s.pending == nil {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestCellularOnlyChangeCommitsAfterReadback(t *testing.T) {
	m, b, s, _ := setup(t)
	c := initialConfig()
	c.Cellular.AutoConfig = false
	c.Cellular.APN = "example.apn"
	out, err := m.Propose(context.Background(), c, testID)
	if err != nil || out.State != "applied" || s.pending != nil || b.current.Cellular.APN != "example.apn" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestPublicConfigurationOmitsPasswords(t *testing.T) {
	c := initialConfig()
	c.Cellular.Password = "fixture-cell-secret"
	data, _ := json.Marshal(c.Public())
	if strings.Contains(string(data), "fixture-wifi-secret") || strings.Contains(string(data), "fixture-cell-secret") {
		t.Fatal("password disclosed")
	}
}

func TestImportRejectsUnknownTrailingOrOversizedData(t *testing.T) {
	for _, input := range []string{`{"version":1,"command":"reboot"}`, `{} {}`, strings.Repeat(" ", 20000)} {
		if _, err := DecodeConfig(strings.NewReader(input)); err == nil {
			t.Fatal("unsafe import accepted")
		}
	}
	data, _ := json.Marshal(initialConfig())
	if _, err := DecodeConfig(strings.NewReader(string(data))); err != nil {
		t.Fatal(err)
	}
}

func TestFileStorePrivateAndRecoverable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := NewFileStore(dir)
	p := Pending{ID: testID, Before: Checkpoint{Config: initialConfig()}, Desired: changedConfig()}
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load()
	if err != nil || loaded.ID != testID || !loaded.Before.Config.Equal(initialConfig()) {
		t.Fatalf("%+v %v", loaded, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
	info, _ := os.Stat(filepath.Join(dir, files[0].Name()))
	if info.Mode().Perm() != 0600 {
		t.Fatal("checkpoint permissions")
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load(); err != nil || p != nil {
		t.Fatalf("%+v %v", p, err)
	}
}
