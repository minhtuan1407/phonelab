package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"math/rand"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

const familyLogin = `{"username":"family","password":"viewer fixture only"}`

func TestFrameRateDefaultsToOneAndRequiresConfirmation(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfigWithFamily(t, b)
	if err := os.WriteFile(cfg.SettingsFile, []byte(`{"mode":"viewers","night":"day","rotation":"270","resolution":"max","zoom":"1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	admin := signIn(t, s)
	family := loginCookie(t, s, familyLogin)
	w := request(s, "GET", "/api/settings", "", admin, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"maxFps":"1"`) || !strings.Contains(w.Body.String(), `"rotation":"270"`) {
		t.Fatalf("existing installation did not receive the cool default: %s", w.Body)
	}
	if w := jsonPost(s, "/api/settings", `{"maxFps":"5"}`, family); w.Code != 403 {
		t.Fatalf("family changed frame rate: %d", w.Code)
	}
	for _, body := range []string{`{"maxFps":"0"}`, `{"maxFps":"05"}`, `{"maxFps":2}`, `{"maxFps":"61"}`} {
		if w := jsonPost(s, "/api/settings", body, admin); w.Code != 400 {
			t.Fatalf("accepted %s", body)
		}
	}
	for _, rate := range []string{"2", "3", "5", "15", "30", "60"} {
		if w := jsonPost(s, "/api/settings", `{"maxFps":"`+rate+`"}`, admin); w.Code != 200 {
			t.Fatalf("did not apply %s: %s", rate, w.Body)
		}
	}
	restarted, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.maxFPS = "1"
	b.mu.Unlock()
	if err := restarted.syncSettings(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if got := b.observed(); got[len(got)-1] != "FPS 60" {
		t.Fatalf("failed to restore saved rate: %v", got)
	}
	if w := jsonPost(s, "/api/settings", `{"maxFps":"1"}`, admin); w.Code != 200 {
		t.Fatalf("could not restore 1 fps: %d", w.Code)
	}
	b.mu.Lock()
	b.reply = func(string) string {
		return brokerReply(200, `{"mode":"viewers","night":"day","rotation":"270","resolution":"max","zoom":"1","fps":1}`)
	}
	b.mu.Unlock()
	if err := s.syncSettings(context.Background(), false); err == nil {
		t.Fatal("observed fps cannot acknowledge an unsupported capture limit")
	}
}

func checkCaptureSettings(t *testing.T, w *httptest.ResponseRecorder, code int, resolution, zoom string, editable bool) {
	t.Helper()
	var got struct {
		Resolution, Zoom string
		Editable         *bool
		Saved            bool
		Error            string
	}
	if w.Code != code || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Resolution != resolution || got.Zoom != zoom ||
		got.Editable == nil || *got.Editable != editable || code == 503 && (!got.Saved || got.Error == "") {
		t.Fatalf("unexpected settings response %d %s", w.Code, w.Body)
	}
}

func TestFamilyZoomAndAdminResolutionAreSharedWithoutLostUpdates(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfigWithFamily(t, b)
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	admin := signIn(t, s)
	family := loginCookie(t, s, familyLogin)
	checkCaptureSettings(t, request(s, "GET", "/api/settings", "", family, nil), 200, "480", "1", false)
	for _, body := range []string{`{"resolution":"1080"}`, `{"zoom":"3"}`, `{"mode":"always","zoom":"3"}`} {
		if w := jsonPost(s, "/api/settings", body, family); w.Code != 403 {
			t.Fatalf("family accessed admin settings with %s: %d", body, w.Code)
		}
	}
	if w := jsonPost(s, "/api/zoom", `{"zoom":"3","resolution":"1080"}`, family); w.Code != 400 {
		t.Fatalf("shared zoom accepted a resolution change: %d", w.Code)
	}
	checkCaptureSettings(t, jsonPost(s, "/api/zoom", `{"zoom":"2"}`, admin), 200, "480", "2", true)
	checkCaptureSettings(t, jsonPost(s, "/api/zoom", `{"zoom":"3"}`, family), 200, "480", "3", false)
	checkCaptureSettings(t, request(s, "GET", "/api/settings", "", admin, nil), 200, "480", "3", true)

	// Neither client sends the value changed by the other.
	start := make(chan struct{})
	familyResult := make(chan *httptest.ResponseRecorder, 1)
	adminResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		familyResult <- jsonPost(s, "/api/zoom", `{"zoom":"4"}`, family)
	}()
	go func() {
		<-start
		adminResult <- jsonPost(s, "/api/settings", `{"resolution":"720","night":"night"}`, admin)
	}()
	close(start)
	if fw, aw := <-familyResult, <-adminResult; fw.Code != 200 || aw.Code != 200 {
		t.Fatalf("concurrent updates returned family=%d admin=%d", fw.Code, aw.Code)
	}
	checkCaptureSettings(t, request(s, "GET", "/api/settings", "", family, nil), 200, "720", "4", false)
	checkCaptureSettings(t, request(s, "GET", "/api/settings", "", admin, nil), 200, "720", "4", true)
	restored, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkCaptureSettings(t, request(restored, "GET", "/api/settings", "", signIn(t, restored), nil), 200, "720", "4", true)
	w := request(s, "GET", "/api/status", "", family, nil)
	var status struct{ Night, Resolution, Zoom, EffectiveResolution, EffectiveZoom string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Night != "night" ||
		status.Resolution != "720" || status.Zoom != "4" || status.EffectiveResolution != "480" || status.EffectiveZoom != "1" {
		t.Fatalf("unexpected camera status %d %s", w.Code, w.Body)
	}
	checkCaptureSettings(t, jsonPost(s, "/api/settings", `{"resolution":"480","zoom":"1"}`, admin), 200, "480", "1", true)
}

func TestLegacyHelperKeepsDesiredCaptureSettingsUntilUpgrade(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfigWithFamily(t, b)
	if err := os.WriteFile(cfg.SettingsFile, []byte(`{"mode":"viewers","night":"day","rotation":"90"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.reply = func(string) string { return brokerReply(200, `{"mode":"viewers","night":"day","rotation":"90"}`) }
	b.mu.Unlock()
	admin := signIn(t, s)
	family := loginCookie(t, s, familyLogin)
	checkCaptureSettings(t, request(s, "GET", "/api/settings", "", admin, nil), 200, "480", "1", true)
	if err := s.syncSettings(context.Background(), false); err == nil {
		t.Fatal("legacy helper incorrectly confirmed the new default frame-rate limit")
	}
	checkCaptureSettings(t, jsonPost(s, "/api/zoom", `{"zoom":"2"}`, family), 503, "480", "2", false)
	checkCaptureSettings(t, jsonPost(s, "/api/settings", `{"resolution":"1080"}`, admin), 503, "1080", "2", true)
	upgraded, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.reply = nil
	b.commands = nil
	b.mu.Unlock()
	if err := upgraded.syncSettings(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	want := []string{"MODE viewers", "NIGHT day", "ROTATE 90", "RESOLUTION 1080", "ZOOM 2", "STATUS"}
	if got := b.observed(); !slices.Equal(got, want) {
		t.Fatalf("helper did not settle on saved settings after restart: %v", got)
	}
}

func TestZoomOnlyAcceptsAuthenticatedBoundedZoomChanges(t *testing.T) {
	s, b, cfg := testSite(t)
	admin := signIn(t, s)
	for _, body := range []string{`{}`, `{"mode":"always"}`, `{"zoom":"2","resolution":"1080"}`, `{"zoom":"2","rotation":"45"}`,
		`{"zoom":"2","night":"day"}`, `{"zoom":"2","editable":"true"}`, `{"zoom":"1","Zoom":"3"}`, `{"zoom":"1","zoom":"3"}`,
		`{"zoom":"0"}`, `{"zoom":"5"}`, `{"zoom":"02"}`, `{"zoom":"1.0"}`, `{"zoom":2}`, `{"zoom":null}`, `{"zoom":""}`,
		`{"zoom":"1"}{"zoom":"2"}`} {
		if w := jsonPost(s, "/api/zoom", body, admin); w.Code != 400 {
			t.Errorf("invalid zoom payload %s returned %d", body, w.Code)
		}
	}
	for _, body := range []string{`{"resolution":"0480"}`, `{"resolution":"4320"}`, `{"resolution":"MAX"}`, `{"resolution":"1080p"}`, `{"resolution":""}`,
		`{"resolution":720}`, `{"resolution":null}`, `{"resolution":"480","resolution":"1080"}`, `{"zoom":"-1"}`} {
		if w := jsonPost(s, "/api/settings", body, admin); w.Code != 400 {
			t.Errorf("invalid settings payload %s returned %d", body, w.Code)
		}
	}
	for _, tc := range []struct {
		header, origin, media string
		code                  int
	}{
		{"", testOrigin, "application/json", 403},
		{"1", "https://other.example", "application/json", 403},
		{"1", testOrigin, "text/plain", 415},
	} {
		w := request(s, "POST", "/api/zoom", `{"zoom":"2"}`, admin, map[string]string{
			"X-Camera-Request": tc.header, "Origin": tc.origin, "Content-Type": tc.media,
		})
		if w.Code != tc.code {
			t.Errorf("zoom request with headers %v returned %d", tc, w.Code)
		}
	}
	if w := jsonPost(s, "/api/zoom", strings.Repeat(" ", 4096)+`{"zoom":"2"}`, admin); w.Code != 413 {
		t.Errorf("oversized zoom payload returned %d", w.Code)
	}
	if w := request(s, "GET", "/api/zoom", "", admin, nil); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("zoom accepted wrong method: %d", w.Code)
	}
	if got := b.observed(); len(got) != 0 {
		t.Fatalf("invalid settings reached camera: %v", got)
	}
	if _, err := os.Stat(cfg.SettingsFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid settings changed the saved configuration")
	}
}

func TestSavedCaptureSettingsRequireCanonicalStrings(t *testing.T) {
	path := t.TempDir() + "/settings.json"
	for _, body := range []string{`{"mode":"viewers","resolution":"4K"}`, `{"mode":"viewers","resolution":null}`, `{"mode":"viewers","resolution":480}`,
		`{"mode":"viewers","zoom":"2x"}`, `{"mode":"viewers","zoom":null}`, `{"mode":"viewers","zoom":"02"}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readSettings(path); err == nil {
			t.Errorf("loaded invalid capture settings %s", body)
		}
	}
}

func TestAdminMaximumResolutionSurvivesRestart(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfigWithFamily(t, b)
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	admin := signIn(t, s)
	family := loginCookie(t, s, familyLogin)
	for _, tier := range []string{"1440", "2160", "max"} {
		body := `{"resolution":"` + tier + `"}`
		if got := jsonPost(s, "/api/settings", body, family); got.Code != 403 {
			t.Fatalf("family set %s: %d", tier, got.Code)
		}
		checkCaptureSettings(t, jsonPost(s, "/api/settings", body, admin), 200, tier, "1", true)
	}
	restarted, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkCaptureSettings(t, request(restarted, "GET", "/api/settings", "", signIn(t, restarted), nil), 200, "max", "1", true)
}

func TestNativeJPEGPassesThroughCheckedFrameWithBoundedSize(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	scene := image.NewYCbCr(image.Rect(0, 0, 4000, 3000), image.YCbCrSubsampleRatio420)
	noise := rand.New(rand.NewSource(1))
	for _, plane := range [][]byte{scene.Y, scene.Cb, scene.Cr} {
		noise.Read(plane)
	}
	for _, tc := range []struct{ quality, code int }{{48, 200}, {100, 502}} {
		var frame bytes.Buffer
		if err := jpeg.Encode(&frame, scene, &jpeg.Options{Quality: tc.quality}); err != nil {
			t.Fatal(err)
		}
		if (frame.Len() <= 8<<20) != (tc.code == 200) {
			t.Fatalf("fixture has unexpected JPEG size %d", frame.Len())
		}
		b.mu.Lock()
		b.reply = func(command string) string {
			if command != "FRAME 2 7" {
				return brokerReply(400, `{"error":"Unexpected request"}`)
			}
			return brokerReply(200, frame.String())
		}
		b.mu.Unlock()
		w := request(s, "GET", "/api/frame?lens=2&generation=7", "", c, nil)
		if w.Code != tc.code {
			t.Fatalf("%d byte JPEG returned %d", frame.Len(), w.Code)
		}
		if tc.code == 200 {
			dimensions, err := jpeg.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
			if err != nil || dimensions.Width != 4000 || dimensions.Height != 3000 ||
				w.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(w.Body.Bytes(), frame.Bytes()) {
				t.Fatal("checked frame did not preserve the native JPEG")
			}
		}
	}
}
