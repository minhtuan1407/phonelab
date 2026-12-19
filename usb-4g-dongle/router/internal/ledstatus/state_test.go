package ledstatus

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/platform"
)

func readyStatus(now time.Time) control.RouterStatus {
	no := false
	return control.RouterStatus{Snapshot: platform.Snapshot{ObservedAt: now,
		WiFi:     platform.WiFiStatus{State: "connected", Mode: "AP"},
		Cellular: platform.CellularStatus{State: "registered", Registration: "home", DataConnected: &no, Internet: "not_tested"}}}
}

func TestJoinedExistingWiFiWithAddressShowsLocalReady(t *testing.T) {
	now := time.Unix(1800000000, 0)
	status := readyStatus(now)
	if err := json.Unmarshal([]byte(`{"state":"connected","mode":"managed","ssid":"Home network","ipv4_addresses":["192.0.2.44"]}`), &status.Snapshot.WiFi); err != nil {
		t.Fatal(err)
	}
	got := Select(Input{Status: status, UIReady: true, Now: now})
	if got.Green != On || got.Red != Off {
		t.Fatal("a joined local Wi-Fi network was reported as a hotspot fault", got)
	}
	for _, state := range []string{"pending_restart", "restart_restoring"} {
		status.SettingsChange.State = state
		got = Select(Input{Status: status, UIReady: true, Now: now})
		if got.Green != Slow {
			t.Fatal("pending mode switch was hidden", state, got)
		}
	}
}

func TestObservedStatesSelectUsefulPatterns(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, tc := range []struct {
		name string
		edit func(*Input)
		want State
	}{
		{"local ready without a paid data session", func(*Input) {}, State{Off, On, Pulse, "ready"}},
		{"connected data is not an Internet proof", func(in *Input) { yes := true; in.Status.Snapshot.Cellular.DataConnected = &yes }, State{Off, On, On, "ready"}},
		{"modem searching", func(in *Input) { in.Status.Snapshot.Cellular.State = "searching" }, State{Off, On, Fast, "ready"}},
		{"SIM locked leaves local service usable", func(in *Input) { in.Status.Snapshot.Cellular = platform.CellularStatus{State: "locked"} }, State{Off, On, Off, "ready"}},
		{"unknown SIM is not registered", func(in *Input) { in.Status.Snapshot.Cellular = platform.CellularStatus{State: "unknown"} }, State{Off, On, Off, "ready"}},
		{"pending confirmation", func(in *Input) { in.Status.SettingsChange.State = "pending_confirmation" }, State{Off, Slow, Pulse, "working"}},
		{"busy operation", func(in *Input) { in.Status.Busy = true }, State{Off, Slow, Pulse, "working"}},
		{"stale observation", func(in *Input) { in.Status.Snapshot.ObservedAt = now.Add(-16 * time.Second) }, State{Fast, Off, Off, "status_stale"}},
		{"explicit stale flag", func(in *Input) { in.Status.Snapshot.Stale = true }, State{Fast, Off, Off, "status_stale"}},
		{"future observation", func(in *Input) { in.Status.Snapshot.ObservedAt = now.Add(time.Second) }, State{Fast, Off, Off, "status_stale"}},
		{"UI unavailable", func(in *Input) { in.UIReady = false }, State{Fast, Off, Off, "ui_unavailable"}},
		{"helper unavailable", func(in *Input) { in.HelperError = errors.New("unavailable") }, State{Fast, Off, Off, "helper_unavailable"}},
		{"AP failed", func(in *Input) { in.Status.Snapshot.WiFi.State = "failed" }, State{Fast, Off, Off, "hotspot_unavailable"}},
		{"radio alone is not an AP", func(in *Input) { in.Status.Snapshot.WiFi.Mode = "managed" }, State{Fast, Off, Off, "hotspot_unavailable"}},
		{"failed recovery takes priority", func(in *Input) { in.Status.SettingsChange.State = "recovery_failed"; in.Starting = true }, State{Fast, Off, Off, "settings_recovery"}},
		{"rollback is visible", func(in *Input) { in.Status.SettingsChange.State = "rolling_back" }, State{Fast, Off, Off, "settings_recovery"}},
		{"first startup before helper", func(in *Input) { in.HelperError = errors.New("not started"); in.Starting = true }, State{On, Slow, Off, "starting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Status: readyStatus(now), UIReady: true, Now: now}
			tc.edit(&in)
			if got := Select(in); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
