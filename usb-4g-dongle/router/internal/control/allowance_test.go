package control

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const carrierAllowance = "Goi quy khach dang su dung:12SMT4G30:4095 MB;0.Quaylai"

func allowanceTime(s string) time.Time {
	v, e := time.Parse(time.RFC3339, s)
	if e != nil {
		panic(e)
	}
	return v
}
func TestAllowanceOnlyParsesUnambiguousPackageIntegerMB(t *testing.T) {
	for _, tc := range []struct {
		reply string
		good  bool
	}{
		{carrierAllowance, true}, {"Goi quy khach dang su dung:DATA:0 MB;0.Quaylai", true},
		{"4095 MB", false}, {"Goi quy khach dang su dung:DATA:4.5 MB;0.Quaylai", false},
		{"Goi quy khach dang su dung:DATA:4 GB;0.Quaylai", false},
		{"Goi quy khach dang su dung:DATA:4 MB;OTHER:5 MB;0.Quaylai", false},
		{"Goi quy khach dang su dung:DATA:4 MB;5 GB;0.Quaylai", false},
		{"Goi quy khach dang su dung:DATA:18446744073709551616 MB;0.Quaylai", false},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			_, _, ok := parseAllowance(tc.reply)
			if ok != tc.good {
				t.Fatalf("parsed=%t want %t", ok, tc.good)
			}
		})
	}
}
func TestAllowancePersistsLatestSamplePerDayAndPrivateAtomicState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	now := allowanceTime("2026-11-17T02:00:00Z")
	tracker.record(now, true, carrierAllowance, "")
	tracker.record(now.Add(time.Hour), true, strings.Replace(carrierAllowance, "4095", "4000", 1), "")
	restarted := NewAllowanceTracker(path)
	got := restarted.Status()
	if len(got.History) != 1 || got.History[0].Day != "2026-11-17" || got.History[0].RemainingMB == nil || *got.History[0].RemainingMB != 4000 || got.LatestReplyAt != "2026-11-17T03:00:00Z" {
		t.Fatalf("%+v", got)
	}
	info, e := os.Stat(path)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unsafe permissions: %v %v", info, e)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatal("unfinished atomic write")
	}
	if restarted.reserve(now.Add(2*time.Hour), true) {
		t.Fatal("manual success did not satisfy day")
	}
}
func TestAllowanceDailyReservationSurvivesRestartAndClockReversal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	before := allowanceTime("2026-11-17T01:59:59Z")
	if tracker.reserve(before, true) || tracker.reserve(before.Add(time.Second), false) {
		t.Fatal("scheduled before 09:00 Vietnam or without credible clock")
	}
	if !tracker.reserve(before.Add(time.Second), true) {
		t.Fatal("09:00 check not reserved")
	}
	tracker = NewAllowanceTracker(path)
	if tracker.reserve(before.Add(time.Hour), true) || tracker.reserve(before.Add(-24*time.Hour), true) {
		t.Fatal("restart/reversal repeated attempt")
	}
	tracker.record(before.Add(-24*time.Hour), true, carrierAllowance, "")
	if len(tracker.Status().History) != 0 {
		t.Fatal("reversal appended past sample")
	}
	if !tracker.reserve(before.Add(24*time.Hour+time.Second), true) {
		t.Fatal("next day not scheduled")
	}
}
func TestAllowanceFailureAndUnsupportedQuotaNeverCreateZeroPoints(t *testing.T) {
	tracker := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance.json"))
	now := allowanceTime("2026-11-17T02:00:00Z")
	tracker.record(now, true, "Goi quy khach dang su dung:DATA:5 GB;0.Quaylai", "")
	if got := tracker.Status(); len(got.History) != 0 || got.LatestStatus != "unplottable" || !strings.Contains(got.LatestReply, "5 GB") {
		t.Fatalf("%+v", got)
	}
	tracker.record(now.Add(time.Hour), true, "", "cellular_balance_failed")
	if got := tracker.Status(); len(got.History) != 0 || got.LatestAttemptError != "cellular_balance_failed" || !strings.Contains(got.LatestReply, "5 GB") {
		t.Fatalf("%+v", got)
	}
	tracker.record(now.Add(2*time.Hour), false, carrierAllowance, "")
	if got := tracker.Status(); len(got.History) != 0 || got.LatestStatus != "clock_untrusted" {
		t.Fatalf("%+v", got)
	}
}
func TestAllowanceCapsCalendarWindowAndPreservesCorruptStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	now := allowanceTime("2025-01-01T02:00:00Z")
	for i := 0; i < 405; i++ {
		tracker.record(now.Add(time.Duration(i)*24*time.Hour), true, carrierAllowance, "")
	}
	got := NewAllowanceTracker(path).Status()
	if len(got.History) != 400 || got.History[0].Day != "2025-01-06" {
		t.Fatalf("count=%d", len(got.History))
	}
	tracker.record(now.Add(900*24*time.Hour), true, carrierAllowance, "")
	if len(tracker.Status().History) != 1 {
		t.Fatal("retained more than 400 calendar days")
	}
	bad := []byte("{broken old history")
	if e := os.WriteFile(path, bad, 0600); e != nil {
		t.Fatal(e)
	}
	tracker = NewAllowanceTracker(path)
	tracker.record(now, true, carrierAllowance, "")
	if tracker.reserve(now.Add(24*time.Hour), true) || tracker.Status().HistoryError == "" || tracker.Status().LatestReply != carrierAllowance {
		t.Fatal("corrupt store did not fail closed with visible manual reply")
	}
	data, _ := os.ReadFile(path)
	if string(data) != string(bad) {
		t.Fatal("corrupt history overwritten")
	}
}
func TestAllowanceSaveFailurePreservesOldHistoryAndShowsManualReply(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allowance.json")
	tracker := NewAllowanceTracker(path)
	now := allowanceTime("2026-11-17T02:00:00Z")
	tracker.record(now, true, carrierAllowance, "")
	if e := os.Rename(dir, dir+"-moved"); e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir + "-moved")
	tracker.record(now.Add(time.Hour), true, strings.Replace(carrierAllowance, "4095", "3999", 1), "")
	got := tracker.Status()
	if got.HistoryError == "" || !strings.Contains(got.LatestReply, "3999") || *got.History[0].RemainingMB != 4095 {
		t.Fatalf("%+v", got)
	}
}

func TestAllowanceReservationKeepsRestartValidAfterLongGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	now := allowanceTime("2024-01-01T02:00:00Z")
	tracker.record(now, true, carrierAllowance, "")
	if !tracker.reserve(now.Add(500*24*time.Hour), true) {
		t.Fatal("new day not reserved")
	}
	restarted := NewAllowanceTracker(path)
	if restarted.Status().HistoryError != "" || restarted.reserve(now.Add(500*24*time.Hour+time.Minute), true) {
		t.Fatal("reservation not restart-safe after long history gap")
	}
}

func TestAllowanceUntrustedClockRetainsReplyWithoutDatingPoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowance.json")
	tracker := NewAllowanceTracker(path)
	tracker.record(allowanceTime("1970-01-01T00:00:00Z"), false, carrierAllowance, "")
	got := NewAllowanceTracker(path).Status()
	if got.LatestReply != carrierAllowance || got.LatestReplyAt != "" || len(got.History) != 0 || got.LatestStatus != "clock_untrusted" {
		t.Fatalf("%+v", got)
	}
}

func TestAllowanceRejectsImpossiblePersistedClock(t *testing.T) {
	for _, timestamp := range []int64{1, 4102444800} {
		t.Run(time.Unix(timestamp, 0).String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "allowance.json")
			data := []byte(`{"version":1,"high_water":` + strconv.FormatInt(timestamp, 10) + `,"summary":{"enabled":true,"schedule":"09:00","timezone":"Asia/Ho_Chi_Minh","history":[]}}`)
			if e := os.WriteFile(path, data, 0600); e != nil {
				t.Fatal(e)
			}
			if NewAllowanceTracker(path).Status().HistoryError == "" {
				t.Fatal("accepted impossible clock in persisted history")
			}
		})
	}
}
