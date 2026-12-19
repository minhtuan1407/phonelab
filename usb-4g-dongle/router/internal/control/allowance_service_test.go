package control

import (
	"context"
	"encoding/json"
	"fmt"
	"homelab/ufi-router/internal/platform"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readyAllowanceService(t *testing.T) (*Service, *AllowanceTracker, string) {
	t.Helper()
	s, _, _, _, clock := newServiceFixture(t)
	clock.Store(allowanceTime("2026-11-17T02:00:00Z").UnixNano())
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	s.options.Allowance = tracker
	s.mu.Lock()
	s.snapshot.ClockSynced = true
	s.snapshot.ObservedAt = s.options.Now()
	s.snapshot.Cellular = platform.CellularStatus{State: "registered", Registration: "home"}
	s.mu.Unlock()
	return s, tracker, path
}
func successfulAllowanceRunner(t *testing.T) *allowanceRunner {
	return &allowanceRunner{t: t, timeout: 150 * time.Second, steps: []allowanceCommand{allowanceStatus(idleAllowance), allowanceInitiate([]byte("USSD session initiated; new reply from network: '"+carrierAllowance+"'"), nil), allowanceModemStatus(idleAllowance)}}
}
func TestAllowanceManualServiceResultUpdatesDurableHistory(t *testing.T) {
	s, _, path := readyAllowanceService(t)
	s.options.Runner = successfulAllowanceRunner(t)
	op, e := s.Submit(context.Background(), Action{Kind: "cellular_balance"})
	if e != nil {
		t.Fatal(e)
	}
	done := awaitOperation(t, s, op.ID)
	status, _ := s.Status(context.Background())
	if done.Result != carrierAllowance || status.Allowance == nil || len(status.Allowance.History) != 1 || len(NewAllowanceTracker(path).Status().History) != 1 {
		t.Fatalf("%+v %+v", done, status.Allowance)
	}
	s.maybeAllowanceCheck()
	status, _ = s.Status(context.Background())
	if len(status.Operations) != 1 {
		t.Fatal("manual success did not suppress automatic check")
	}
}
func TestAllowanceAutomaticUsesQueueAndPersistsAttemptBeforeSend(t *testing.T) {
	s, _, path := readyAllowanceService(t)
	s.options.Runner = &reservedAllowanceRunner{t: t, path: path, inner: successfulAllowanceRunner(t)}
	s.maybeAllowanceCheck()
	status, _ := s.Status(context.Background())
	if len(status.Operations) != 1 {
		t.Fatal("due allowance not queued")
	}
	done := awaitOperation(t, s, status.Operations[0].ID)
	if done.State != "completed" {
		t.Fatalf("%+v", done)
	}
	s.maybeAllowanceCheck()
	status, _ = s.Status(context.Background())
	if len(status.Operations) != 1 {
		t.Fatal("automatic repeated")
	}
}

type reservedAllowanceRunner struct {
	t     *testing.T
	path  string
	inner *allowanceRunner
}

func (r *reservedAllowanceRunner) Run(ctx context.Context, p string, args ...string) ([]byte, error) {
	r.t.Helper()
	data, e := os.ReadFile(r.path)
	var state allowanceState
	if e != nil || json.Unmarshal(data, &state) != nil || state.AutomaticDay != "2026-11-17" {
		r.t.Error("carrier reached before durable daily attempt")
	}
	return r.inner.Run(ctx, p, args...)
}
func TestAllowanceAutomaticHonorsReadyBusyRecoveryAndClockGates(t *testing.T) {
	for _, gate := range []string{"busy", "recovery", "not_registered", "stale", "clock"} {
		t.Run(gate, func(t *testing.T) {
			s, _, path := readyAllowanceService(t)
			switch gate {
			case "busy":
				s.mu.Lock()
				s.busy = true
				s.mu.Unlock()
			case "recovery":
				s.options.Manager.store.Save(Pending{ID: strings.Repeat("a", 32)})
			case "not_registered":
				s.snapshot.Cellular.Registration = "searching"
			case "stale":
				s.snapshot.ObservedAt = s.options.Now().Add(-time.Minute)
			case "clock":
				s.snapshot.ClockSynced = false
			}
			s.maybeAllowanceCheck()
			status, _ := s.Status(context.Background())
			if len(status.Operations) != 0 {
				t.Fatal("gate bypassed")
			}
			if _, e := os.Stat(path); !os.IsNotExist(e) {
				t.Fatal("gated attempt reserved day")
			}
		})
	}
}

// Every variable snapshot string here is accepted by the real Collector. Its
// three status command outputs each exactly fill the existing 64 KiB limit.
func largestAllowanceSnapshot(t *testing.T, now time.Time) platform.Snapshot {
	t.Helper()
	root := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		full := filepath.Join(root, path)
		if e := os.MkdirAll(filepath.Dir(full), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(full, []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("etc/hostname", strings.Repeat("<", 256))
	write("proc/sys/kernel/osrelease", strings.Repeat("<", 256))
	releasePrefix := `PRETTY_NAME="`
	releaseSuffix := `"`
	write("etc/os-release", releasePrefix+strings.Repeat("<", 8192-len(releasePrefix)-len(releaseSuffix))+releaseSuffix)
	write("proc/sys/kernel/random/boot_id", strings.Repeat("<", 128))
	write("proc/uptime", "1.7976931348623157e308 0")
	var stations, leases strings.Builder
	for i := 0; i < 64; i++ {
		mac := fmt.Sprintf("02:00:00:00:00:%02x", i)
		fmt.Fprintf(&stations, "Station %s (on wlan0)\n signal: -150 dBm\n authorized: yes\n", mac)
		fmt.Fprintf(&leases, "%d %s 192.168.72.%d %s *\n", now.Add(time.Hour).Unix(), mac, i+2, strings.Repeat("<", 64))
	}
	write("var/lib/NetworkManager/dnsmasq-wlan0.leases", leases.String())
	networkPrefix, networkSuffix := "wlan0:wifi:", ":ufi-hotspot\n"
	wifiPrefix, wifiSuffix := "ssid ", "\ntype AP\nchannel 196 (5980 MHz)\n"
	modemPrefix := `{"modem":{"generic":{"state":"registered","unlock-required":"none","access-technologies":["lte","<"],"signal-quality":{"value":"100","recent":"yes"},"revision":"`
	modemSuffix := `"},"3gpp":{"registration-state":"home","operator-name":"<"}}}`
	outputs := map[string]string{
		"/usr/bin/nmcli -t -f DEVICE,TYPE,STATE,CONNECTION device status": networkPrefix + strings.Repeat("<", 65536-len(networkPrefix)-len(networkSuffix)) + networkSuffix,
		"/usr/sbin/iw dev wlan0 info":                                     wifiPrefix + strings.Repeat("<", 65536-len(wifiPrefix)-len(wifiSuffix)) + wifiSuffix,
		"/usr/bin/mmcli -m any --output-json":                             modemPrefix + strings.Repeat("<", 65536-len(modemPrefix)-len(modemSuffix)) + modemSuffix,
		"/usr/sbin/iw dev wlan0 station dump":                             stations.String(),
		"/usr/bin/nmcli -g IP4.ADDRESS device show wlan0":                 "192.168.72.1/24\n192.168.11.1/24\n192.168.12.1/24\n192.168.13.1/24\n",
	}
	collector := platform.NewCollector(root, allowanceSnapshotRunner(outputs))
	collector.Now = func() time.Time { return now }
	collector.ClockSynced = func() bool { return true }
	snapshot := collector.Collect(context.Background())
	if len(snapshot.Clients) != 64 || len(snapshot.Cellular.Firmware) < 65000 || len(snapshot.WiFi.SSID) < 65000 || len(snapshot.WiFi.State) < 65000 {
		t.Fatal("maximum accepted snapshot fixture was not collected")
	}
	return snapshot
}

type allowanceSnapshotRunner map[string]string

func (r allowanceSnapshotRunner) Run(_ context.Context, program string, args ...string) ([]byte, error) {
	return []byte(r[program+" "+strings.Join(args, " ")]), nil
}
func fillLargestAllowanceStatus(t *testing.T, s *Service) {
	t.Helper()
	// This fixture replaces complete published state and immutable options. Stop
	// background sampling first, while keeping Status and the Unix server usable.
	s.Close()
	tracker := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance.json"))
	start := allowanceTime("2025-01-01T02:00:00Z")
	for i := 0; i < 400; i++ {
		tracker.record(start.Add(time.Duration(i)*24*time.Hour), true, "Goi quy khach dang su dung:"+strings.Repeat("A", 32)+":18446744073709551615 MB;0.Quaylai", "")
	}
	tracker.record(start.Add(399*24*time.Hour+time.Hour), true, strings.Repeat("\x00", 4096), "")
	snapshot := largestAllowanceSnapshot(t, s.options.Now())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.options.Allowance = tracker
	s.snapshot = snapshot
	s.history = make([]MetricPoint, 120)
	for i := range s.history {
		f := 99.99999999999999
		s.history[i] = MetricPoint{UptimeSeconds: math.MaxFloat64, CPUBusyPercent: &f, MemoryAvailableBytes: ^uint64(0), WiFiRXBytes: ^uint64(0), WiFiTXBytes: ^uint64(0)}
	}
	s.operations = make([]Operation, 32)
	for i := range s.operations {
		s.operations[i] = Operation{ID: strings.Repeat("a", 32), Kind: "cellular_balance", State: "completed"}
	}
	s.operations[31].Result = strings.Repeat("\x00", 4096)
}
func TestAllowanceStatusPreservesCompleteBoundedSnapshot(t *testing.T) {
	s, _, _, _, _ := newServiceFixture(t)
	fillLargestAllowanceStatus(t, s)
	status, _ := s.Status(context.Background())
	data, e := json.Marshal(unixReply{Status: &status})
	if e != nil || len(data) > 2*1024*1024 {
		t.Fatalf("Unix status exceeds 2 MiB: %d %v", len(data), e)
	}
	if len(status.History) != 120 || len(status.Allowance.History) != 400 || len(status.Snapshot.Clients) != 64 || len(status.Allowance.LatestReply) != 4096 || len(status.Operations[31].Result) != 4096 {
		t.Fatalf("status fields dropped to meet cap; serialized bytes=%d, metric count=%d", len(data), len(status.History))
	}
	t.Logf("Complete maximum-source status envelope: %d bytes", len(data))
}
func TestUnixAllowanceRoundTripPreservesCompleteBoundedSnapshot(t *testing.T) {
	client, s, _ := unixFixture(t, uint32(os.Getuid()))
	fillLargestAllowanceStatus(t, s)
	status, e := client.Status(context.Background())
	if e != nil {
		t.Fatalf("bounded allowance status unavailable through Unix transport: %v", e)
	}
	if len(status.History) != 120 || len(status.Allowance.History) != 400 || len(status.Snapshot.Clients) != 64 || len(status.Snapshot.System.Distribution) < 8000 || len(status.Snapshot.Cellular.Firmware) < 65000 || len(status.Allowance.LatestReply) != 4096 || len(status.Operations[31].Result) != 4096 {
		t.Fatal("complete status did not survive Unix round trip")
	}
	// A service without tracking can retain all 32 raw operation results. It
	// must also fit the same frame bound without losing its legacy history.
	s.mu.Lock()
	s.options.Allowance = nil
	for i := range s.operations {
		s.operations[i].Result = strings.Repeat("\x00", 4096)
	}
	s.mu.Unlock()
	status, e = client.Status(context.Background())
	if e != nil {
		t.Fatalf("legacy operation history exceeds bounded transport: %v", e)
	}
	if status.Allowance != nil || len(status.History) != 120 || len(status.Operations) != 32 {
		t.Fatal("legacy status fields lost")
	}
	for _, op := range status.Operations {
		if len(op.Result) != 4096 {
			t.Fatal("legacy raw operation result lost")
		}
	}
	data, e := json.Marshal(unixReply{Status: &status})
	if e != nil || len(data) > maxControlReplyBytes {
		t.Fatalf("legacy envelope exceeds reply cap: %d %v", len(data), e)
	}
	t.Logf("Complete legacy maximum-source status envelope: %d bytes", len(data))

}

func TestAllowanceAutomaticFailureIsDurablyNotRetried(t *testing.T) {
	s, _, path := readyAllowanceService(t)
	s.options.Runner = &allowanceRunner{t: t, timeout: 150 * time.Second, steps: []allowanceCommand{allowanceStatus(`{"modem":{"3gpp":{"ussd":{"status":"active"}}}}`)}}
	s.maybeAllowanceCheck()
	status, _ := s.Status(context.Background())
	if len(status.Operations) != 1 {
		t.Fatal("automatic operation missing")
	}
	done := awaitOperation(t, s, status.Operations[0].ID)
	if done.State != "failed" || done.ErrorCode != "cellular_balance_busy" {
		t.Fatalf("%+v", done)
	}
	restarted := NewAllowanceTracker(path)
	if restarted.Status().LatestAttemptError != "cellular_balance_busy" || len(restarted.Status().History) != 0 || restarted.reserve(s.options.Now().Add(time.Hour), true) {
		t.Fatal("failed automatic attempt retried or plotted")
	}
}

func TestAllowanceReservationOnlyRestartIsInterruptedWithoutRetry(t *testing.T) {
	s, tracker, path := readyAllowanceService(t)
	now := s.options.Now()
	tracker.record(now.Add(-24*time.Hour), true, carrierAllowance, "")
	if !tracker.reserve(now, true) {
		t.Fatal("attempt not reserved")
	}
	s.options.Allowance = NewAllowanceTracker(path)
	s.options.Runner = &allowanceRunner{t: t} // Any modem command is unexpected.
	s.maybeAllowanceCheck()
	status, err := s.Status(context.Background())
	if err != nil || len(status.Operations) != 0 {
		t.Fatal("interrupted attempt retried", err)
	}
	got := status.Allowance
	if got.LatestStatus != "interrupted" || got.LatestAttemptError != "cellular_balance_unknown" || len(got.History) != 1 || got.History[0].RemainingMB == nil || *got.History[0].RemainingMB != 4095 {
		t.Fatalf("interrupted reservation is not terminal with history retained: %+v", got)
	}
	if s.options.Allowance.reserve(now.Add(time.Hour), true) {
		t.Fatal("reservation lost")
	}
	if NewAllowanceTracker(path).Status().LatestStatus != "interrupted" {
		t.Fatal("second restart lost uncertainty")
	}
}
