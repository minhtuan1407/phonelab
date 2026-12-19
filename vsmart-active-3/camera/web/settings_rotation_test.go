package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMountRotationPersistsAndReconcilesAcrossRestarts(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	if err := os.WriteFile(cfg.SettingsFile, []byte(`{"mode":"always","night":"day"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := signIn(t, s)
	check := func(w *httptest.ResponseRecorder, status int, rotation string) {
		t.Helper()
		var data struct{ Mode, Night, Rotation string }
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &data) != nil ||
			data.Mode != "always" || data.Night != "day" || data.Rotation != rotation {
			t.Fatalf("unexpected mount setting %d %s", w.Code, w.Body)
		}
	}
	check(request(s, "GET", "/api/settings", "", c, nil), 200, "0")
	check(jsonPost(s, "/api/settings", `{"rotation":"18"}`, c), 200, "18")
	check(jsonPost(s, "/api/settings", `{"rotation":"18"}`, c), 200, "18")
	if got := b.observed(); !slices.Equal(got, []string{"STATUS", "MODE always", "NIGHT day", "ROTATE 18", "STATUS"}) {
		t.Fatalf("camera command sequence %v", got)
	}
	restored, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.rotation = "0"
	b.commands = nil
	b.mu.Unlock()
	if err := restored.syncSettings(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if got := b.observed(); !slices.Equal(got, []string{"MODE always", "ROTATE 18"}) {
		t.Fatalf("camera did not restore saved angle after restart: %v", got)
	}
	for _, body := range []string{`{"rotation":"360"}`, `{"rotation":"-1"}`, `{"rotation":"1.5"}`, `{"rotation":""}`,
		`{"rotation":"+0"}`, `{"rotation":"018"}`, `{"rotation":null}`, `{"rotation":18}`, `{"rotation":"0","rotation":"359"}`} {
		if w := jsonPost(s, "/api/settings", body, c); w.Code != 400 {
			t.Fatalf("invalid angle %s returned %d", body, w.Code)
		}
	}
	check(jsonPost(s, "/api/settings", `{"rotation":"359"}`, c), 200, "359")
	check(jsonPost(s, "/api/settings", `{"rotation":"0"}`, c), 200, "0")
}

func TestLegacyCameraConfirmsUnrotatedAndKeepsNonzeroAnglePending(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	b.mu.Lock()
	b.reply = func(command string) string {
		if strings.HasPrefix(command, "ROTATE ") {
			return brokerReply(400, `{"error":"Invalid command"}`)
		}
		return brokerReply(200, `{"mode":"viewers","night":"auto"}`)
	}
	b.mu.Unlock()
	if err := s.syncSettings(context.Background(), false); err == nil {
		t.Fatal("legacy helper has no frame-rate limit to confirm")
	}
	w := jsonPost(s, "/api/settings", `{"rotation":"90"}`, c)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"saved":true`) || !strings.Contains(w.Body.String(), `"rotation":"90"`) {
		t.Fatalf("unconfirmed rotation: %d %s", w.Code, w.Body)
	}
	b.mu.Lock()
	b.reply = nil
	b.commands = nil
	b.mu.Unlock()
	if err := s.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := b.observed(); !slices.Equal(got, []string{"STATUS", "ROTATE 90"}) {
		t.Fatalf("rotation still pending after helper upgrade: %v", got)
	}
}
