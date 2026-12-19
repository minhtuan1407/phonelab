// Package ledstatus reads router observations and owns the three GPIO lights.
// It never changes networking or equates a modem data session with Internet.
package ledstatus

import (
	"time"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/platform"
)

type Pattern string

const (
	Off   Pattern = "off"
	On    Pattern = "on"
	Slow  Pattern = "slow_blink"
	Fast  Pattern = "fast_blink"
	Pulse Pattern = "registered_pulse"
)

type State struct {
	Red    Pattern `json:"red"`
	Green  Pattern `json:"green"`
	Blue   Pattern `json:"blue"`
	Reason string  `json:"reason"`
}

type Input struct {
	Status      control.RouterStatus
	HelperError error
	UIReady     bool
	Starting    bool
	Now         time.Time
}

func Fault(reason string) State { return State{Fast, Off, Off, reason} }
func starting() State           { return State{On, Slow, Off, "starting"} }

func Select(in Input) State {
	if in.HelperError != nil || in.Status.Snapshot.ObservedAt.IsZero() {
		if in.Starting {
			return starting()
		}
		return Fault("helper_unavailable")
	}
	s := in.Status.Snapshot
	age := in.Now.Sub(s.ObservedAt)
	if s.Stale || age < 0 || age > 15*time.Second {
		return Fault("status_stale")
	}
	switch in.Status.SettingsChange.State {
	case "rolling_back", "recovery_failed":
		return Fault("settings_recovery")
	}
	if !in.UIReady {
		if in.Starting {
			return starting()
		}
		return Fault("ui_unavailable")
	}
	blue := cellularPattern(s.Cellular)
	if in.Status.Busy || in.Status.SettingsChange.State == "applying" || in.Status.SettingsChange.State == "pending_restart" || in.Status.SettingsChange.State == "restart_restoring" || in.Status.SettingsChange.State == "pending_confirmation" {
		return State{Off, Slow, blue, "working"}
	}
	joinedClient := s.WiFi.Mode == "managed" && s.WiFi.SSID != "" && len(s.WiFi.IPv4Addresses) > 0
	if s.WiFi.State != "connected" || s.WiFi.Mode != "AP" && !joinedClient {
		if in.Starting {
			return starting()
		}
		return Fault("hotspot_unavailable")
	}
	return State{Off, On, blue, "ready"}
}

func cellularPattern(s platform.CellularStatus) Pattern {
	if s.DataConnected != nil && *s.DataConnected {
		return On
	}
	switch s.State {
	case "searching", "connecting", "enabling", "initializing", "registering":
		return Fast
	case "registered", "connected":
		return Pulse
	}
	if s.State != "locked" && s.State != "unknown" && (s.Registration == "home" || s.Registration == "roaming") {
		return Pulse
	}
	return Off
}
