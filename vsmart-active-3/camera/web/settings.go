package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

type settings struct {
	Mode       string `json:"mode"`
	Night      string `json:"night"`
	Rotation   string `json:"rotation"`
	Resolution string `json:"resolution"`
	Zoom       string `json:"zoom"`
	MaxFPS     string `json:"maxFps"`
}

var settingNames = []string{"mode", "night", "rotation", "resolution", "zoom", "maxFps"}

// Migrate existing installations to the low-power rate while preserving their other choices.
func legacyCaptureSettings() settings {
	return settings{Rotation: "0", Resolution: "480", Zoom: "1", MaxFPS: "1"}
}

func (v settings) valid() bool {
	degrees, err := strconv.Atoi(v.Rotation)
	return err == nil && degrees >= 0 && degrees < 360 && strconv.Itoa(degrees) == v.Rotation &&
		(v.Mode == "viewers" || v.Mode == "always") && (v.Night == "auto" || v.Night == "day" || v.Night == "night") &&
		slices.Contains([]string{"480", "720", "1080", "1440", "2160", "max"}, v.Resolution) &&
		slices.Contains([]string{"1", "2", "3", "5", "15", "30", "60"}, v.MaxFPS) &&
		(v.Zoom == "1" || v.Zoom == "2" || v.Zoom == "3" || v.Zoom == "4")
}

func (v settings) updated(fields map[string]string) settings {
	for key, value := range fields {
		switch key {
		case "mode":
			v.Mode = value
		case "night":
			v.Night = value
		case "rotation":
			v.Rotation = value
		case "resolution":
			v.Resolution = value
		case "zoom":
			v.Zoom = value
		case "maxFps":
			v.MaxFPS = value
		}
	}
	return v
}

func readSettings(path string) (settings, error) {
	saved := legacyCaptureSettings()
	saved.Night = "auto"
	data, err := boundedFile(path, 1024)
	if errors.Is(err, os.ErrNotExist) {
		saved.Mode = "viewers"
		return saved, nil
	}
	if err != nil {
		return settings{}, errors.New("cannot read saved camera settings")
	}
	fields, ok := stringFields(data, settingNames)
	saved = saved.updated(fields)
	if !ok || !saved.valid() {
		return settings{}, errors.New("invalid saved camera settings")
	}
	return saved, nil
}

var errDirectorySync = errors.New("settings directory did not confirm the write")

func saveSettings(path string, desired settings) error {
	return saveJSON(path, desired)
}

func saveJSON(path string, desired any) error {
	dir := filepath.Dir(path)
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	temp, err := os.CreateTemp(dir, ".camera-settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = json.NewEncoder(temp).Encode(desired); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	if err := directory.Sync(); err != nil {
		return errDirectorySync
	}
	return nil
}

var errSettingsSync = errors.New("camera settings synchronization failed")

// The caller serializes the acknowledgement sequence with all settings updates.
func (s *site) brokerSettings(ctx context.Context, command string) (settings, error) {
	reply, err := s.bridge.request(ctx, command)
	if err != nil {
		return settings{}, err
	}
	// Only the requested settings acknowledge these commands. Effective values can
	// stay lower while a lens or the thermal policy limits the camera.
	var status map[string]json.RawMessage
	if reply.status != 200 || json.Unmarshal(reply.body, &status) != nil {
		return settings{}, errSettingsSync
	}
	fields := make(map[string]string, len(settingNames))
	for _, key := range settingNames {
		if raw, present := status[key]; present {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return settings{}, errSettingsSync
			}
			fields[key] = value
		}
	}
	actual := legacyCaptureSettings().updated(fields)
	if !actual.valid() {
		return settings{}, errSettingsSync
	}
	// Older helpers can report their measured fps but cannot enforce the new default.
	if _, ok := fields["maxFps"]; !ok {
		actual.MaxFPS = ""
	}
	return actual, nil
}

func (s *site) reconcile(ctx context.Context, startup bool) error {
	// STATUS is passive. Only authenticated frame or video requests renew a viewing lease.
	first := "STATUS"
	if startup {
		first = "MODE " + s.desired.Mode
	}
	actual, err := s.brokerSettings(ctx, first)
	if err != nil {
		return err
	}
	if startup && actual.Mode != s.desired.Mode {
		return errSettingsSync
	}
	for _, change := range []struct {
		command string
		actual  *string
		desired string
	}{
		{"MODE", &actual.Mode, s.desired.Mode},
		{"NIGHT", &actual.Night, s.desired.Night},
		{"ROTATE", &actual.Rotation, s.desired.Rotation},
		{"RESOLUTION", &actual.Resolution, s.desired.Resolution},
		{"ZOOM", &actual.Zoom, s.desired.Zoom},
		{"FPS", &actual.MaxFPS, s.desired.MaxFPS},
	} {
		if *change.actual == change.desired {
			continue
		}
		actual, err = s.brokerSettings(ctx, change.command+" "+change.desired)
		if err != nil {
			return err
		}
		if *change.actual != change.desired {
			return errSettingsSync
		}
	}
	if actual != s.desired {
		return errSettingsSync
	}
	return nil
}

func (s *site) syncSettings(ctx context.Context, startup bool) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.reconcile(ctx, startup)
}

type settingsResponse struct {
	settings
	Editable bool   `json:"editable"`
	Saved    bool   `json:"saved,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (s *site) settings(w http.ResponseWriter, r *http.Request, admin bool) {
	switch r.Method {
	case "GET":
		s.settingsMu.Lock()
		desired := s.desired
		s.settingsMu.Unlock()
		writeJSON(w, 200, settingsResponse{settings: desired, Editable: admin})
	case "POST":
		if !admin {
			writeError(w, 403, "Administrator access required.")
			return
		}
		s.updateSettings(w, r, admin, settingNames...)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, 405, "Method unavailable.")
	}
}

func (s *site) updateSettings(w http.ResponseWriter, r *http.Request, admin bool, allowed ...string) {
	fields, ok := input(w, r, allowed...)
	if !ok {
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	next := s.desired.updated(fields)
	if len(fields) == 0 || !next.valid() {
		writeError(w, 400, "Invalid camera settings.")
		return
	}
	if next != s.desired {
		if err := saveSettings(s.cfg.SettingsFile, next); err != nil {
			if errors.Is(err, errDirectorySync) {
				// The rename succeeded. Keep the live state consistent with the visible file.
				s.desired = next
				writeError(w, 500, "Settings updated, but storage did not confirm the write.")
				return
			}
			writeError(w, 500, "Could not save camera settings.")
			return
		}
		s.desired = next
	}
	response := settingsResponse{settings: next, Editable: admin}
	if err := s.reconcile(r.Context(), false); err != nil {
		response.Saved = true
		response.Error = "Settings saved. Waiting for camera confirmation."
		writeJSON(w, 503, response)
		return
	}
	writeJSON(w, 200, response)
}

type healthLog struct {
	message string
	written time.Time
}

func (h *healthLog) report(logger *log.Logger, now time.Time, err error) {
	message := "camera bridge ready, settings synchronized"
	if errors.Is(err, errBridgeUnavailable) {
		message = "camera bridge unavailable, retrying"
	} else if errors.Is(err, errBridgeAuth) {
		message = "camera bridge rejected service authentication, retrying"
	} else if err != nil {
		message = "camera settings synchronization failed, retrying"
	}
	if !h.written.IsZero() {
		elapsed := now.Sub(h.written)
		if elapsed < 30*time.Second || message == h.message && (err == nil || elapsed < 5*time.Minute) {
			return
		}
	}
	logger.Print(message)
	h.message, h.written = message, now
}

func (s *site) monitor(ctx context.Context, logger *log.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var health healthLog
	startup := true
	for {
		err := s.syncSettings(ctx, startup)
		if ctx.Err() != nil {
			return
		}
		health.report(logger, s.now(), err)
		startup = false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
