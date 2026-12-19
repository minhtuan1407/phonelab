package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGuestPortConfigurationKeepsPublicOriginFixed(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	cfg.ListenAddress = ""
	s, err := newSite(cfg)
	if err != nil || s.cfg.ListenAddress != "192.168.50.55" || s.cfg.HTTPPort != 80 || s.cfg.HTTPSPort != 443 {
		t.Fatal("public listener defaults failed")
	}
	cfg.ListenAddress = "0.0.0.0"
	cfg.HTTPPort, cfg.HTTPSPort = 18080, 18443
	s, err = newSite(cfg)
	if err != nil || s.cfg.HTTPPort != 18080 || s.cfg.HTTPSPort != 18443 {
		t.Fatal("unprivileged guest ports unavailable")
	}
	for _, change := range []func(*config){
		func(c *config) { c.Address = "0.0.0.0" }, func(c *config) { c.HTTPPort = -1 },
		func(c *config) { c.HTTPSPort = 65536 }, func(c *config) { c.HTTPPort = c.HTTPSPort },
		func(c *config) { c.ListenAddress = "::" }, func(c *config) { c.BridgeAddress = "unrelated.example:18765" },
		func(c *config) { c.BridgeAddress = "192.168.50.73:18765" }, func(c *config) { c.Iterations = 0 },
		func(c *config) { c.PasswordHash = "invalid" }, func(c *config) { c.SettingsFile = "relative" },
	} {
		changed := cfg
		change(&changed)
		if _, err := newSite(changed); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestAlternateHomeLANHasItsOwnTrustedOrigin(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	cfg.Address = "192.168.88.45"
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.redirectHTTP(w, httptest.NewRequest("POST", "http://untrusted.example/secret", nil))
	if got := w.Header().Get("Location"); got != "https://192.168.88.45/" || w.Code != 303 {
		t.Fatalf("redirect %s %d", got, w.Code)
	}
	req := httptest.NewRequest("POST", "https://192.168.88.45/api/login", strings.NewReader(goodLogin))
	req.Header.Set("X-Camera-Request", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://192.168.88.45:443")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("configured origin rejected: %d", w.Code)
	}
	if w := request(s, "GET", "/login", "", nil, nil); w.Code != 403 {
		t.Fatal("previous trusted host still accepted")
	}
	cfg.Address = "198.51.100.53"
	if _, err := newSite(cfg); err == nil {
		t.Fatal("public IP was accepted as home network")
	}
}

func TestRejectedTokenCannotReachPhoneCommands(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	if err := os.WriteFile(cfg.BridgeTokenFile, []byte(strings.Repeat("cd", 32)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := signIn(t, s)
	if w := request(s, "GET", "/api/frame", "", c, nil); w.Code != 503 {
		t.Fatalf("invalid bridge credential gave %d", w.Code)
	}
	if len(b.observed()) != 0 {
		t.Fatal("wrong bridge credential reached camera")
	}
}

func TestCrossOriginFrameCannotKeepCameraActive(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	w := request(s, "GET", "/api/frame", "", c, map[string]string{"Origin": "https://external.example"})
	if w.Code != 403 || len(b.observed()) != 0 {
		t.Fatalf("cross-origin frame reached capture: %d", w.Code)
	}
}

func TestBridgeReadStopsWhenClientCancels(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan struct{})
	peerClosed := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		reader.ReadString('\n')
		reader.ReadString('\n')
		close(received)
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := reader.ReadByte(); errors.Is(err, io.EOF) {
			close(peerClosed)
		}
	}()
	b := cameraBridge{address: ln.Addr().String(), token: testToken, inFlight: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := b.request(ctx, "FRAME"); result <- err }()
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("command did not reach peer")
	}
	if _, err := b.request(ctx, "FRAME"); !errors.Is(err, errBridgeBusy) {
		t.Fatal("unbounded simultaneous bridge requests")
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("canceled frame succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("request did not cancel")
	}
	select {
	case <-peerClosed:
	case <-time.After(time.Second):
		t.Fatal("canceled client kept camera connection open")
	}
}

func TestHealthMessagesAreBoundedAndExcludeErrorContents(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	now := time.Now()
	h := healthLog{}
	h.report(logger, now, nil)
	h.report(logger, now.Add(time.Second), errBridgeUnavailable)
	h.report(logger, now.Add(30*time.Second), errBridgeUnavailable)
	h.report(logger, now.Add(time.Minute), errBridgeUnavailable)
	h.report(logger, now.Add(6*time.Minute), fmt.Errorf("private fixture wrapped: %w", errSettingsSync))
	h.report(logger, now.Add(7*time.Minute), nil)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[1], "unavailable") || !strings.Contains(lines[2], "synchronization failed") ||
		!strings.Contains(lines[3], "ready") || strings.Contains(buf.String(), "private fixture") {
		t.Fatalf("unexpected operator log %q", buf.String())
	}
}

func TestRealListenersServeTLSAndDoNotLogRequests(t *testing.T) {
	s, _, _ := testSite(t)
	keyPair := httptest.NewTLSServer(http.NotFoundHandler())
	defer keyPair.Close()
	plain, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	secure, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer secure.Close()
	var logBuffer bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	end := make(chan error, 1)
	go func() {
		end <- serveListeners(ctx, s, keyPair.TLS.Certificates[0], plain, secure, log.New(&logBuffer, "", 0))
	}()
	client := keyPair.Client()
	client.Timeout = 2 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	redirect, err := client.Get("http://" + plain.Addr().String() + "/private-fixture")
	if err != nil {
		t.Fatal(err)
	}
	redirect.Body.Close()
	if redirect.StatusCode != 303 || redirect.Header.Get("Location") != testOrigin+"/" {
		t.Fatal("cleartext listener did not redirect to secure root")
	}
	for _, method := range []string{"GET", "HEAD"} {
		req, err := http.NewRequest(method, "https://"+secure.Addr().String()+"/login?private-fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "192.168.50.55"
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.TLS == nil || resp.StatusCode != 200 || method == "HEAD" && len(body) != 0 {
			t.Fatalf("%s login on TLS: %d %v", method, resp.StatusCode, err)
		}
	}
	cancel()
	if err := <-end; err != nil {
		t.Fatal(err)
	}
	if got := logBuffer.String(); strings.Contains(got, "private-fixture") || strings.Contains(got, "127.0.0.1") ||
		strings.Contains(got, testToken) || !strings.Contains(got, "started") {
		t.Fatalf("unexpected logs %q", got)
	}
}

func TestConcurrentModeRequestsLeaveAcknowledgedPersistedState(t *testing.T) {
	s, b, cfg := testSite(t)
	c := signIn(t, s)
	var callers sync.WaitGroup
	for _, mode := range []string{"always", "viewers", "always", "viewers", "always", "viewers"} {
		callers.Add(1)
		go func() {
			defer callers.Done()
			w := jsonPost(s, "/api/settings", `{"mode":"`+mode+`"}`, c)
			if w.Code != 200 {
				t.Errorf("update %s = %d", mode, w.Code)
			}
		}()
	}
	callers.Wait()
	b.mu.Lock()
	actual := b.mode
	b.mu.Unlock()
	saved, err := readSettings(cfg.SettingsFile)
	if err != nil || saved.Mode != actual {
		t.Fatalf("saved mode %q disagrees with acknowledged %q", saved, actual)
	}
}

func TestIndependentNightUpdatesPreserveLegacyIdleMode(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	if err := os.WriteFile(cfg.SettingsFile, []byte(`{"mode":"always"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := signIn(t, s)
	check := func(w *httptest.ResponseRecorder, mode, night string) {
		t.Helper()
		var got struct {
			Mode     string
			Night    string
			Editable bool
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Editable || got.Mode != mode || got.Night != night {
			t.Fatalf("settings response %d %s", w.Code, w.Body)
		}
	}
	check(request(s, "GET", "/api/settings", "", c, nil), "always", "auto")
	check(jsonPost(s, "/api/settings", `{"night":"night"}`, c), "always", "night")
	check(jsonPost(s, "/api/settings", `{"mode":"viewers"}`, c), "viewers", "night")
	check(jsonPost(s, "/api/settings", `{"mode":"always","night":"day"}`, c), "always", "day")
	for _, body := range []string{`{}`, `{"night":""}`, `{"mode":"always","night":"other"}`, `{"night":"day","night":"night"}`, `{"nightActive":"true"}`} {
		if w := jsonPost(s, "/api/settings", body, c); w.Code != 400 {
			t.Fatalf("invalid settings accepted: %s", body)
		}
	}
	data, err := os.ReadFile(cfg.SettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]string
	if json.Unmarshal(data, &saved) != nil || len(saved) != 6 || saved["mode"] != "always" || saved["night"] != "day" || saved["rotation"] != "0" || saved["resolution"] != "480" || saved["zoom"] != "1" || saved["maxFps"] != "1" {
		t.Fatal("night mode was not persisted with idle setting")
	}
}

func TestPartialBridgeApplyRetriesOnlyOutstandingSetting(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	b.mu.Lock()
	b.reply = func(command string) string {
		switch command {
		case "MODE always":
			b.mode = "always"
		case "NIGHT night":
			return brokerReply(503, `{"error":"camera restarting"}`)
		}
		return b.status()
	}
	b.mu.Unlock()
	w := jsonPost(s, "/api/settings", `{"mode":"always","night":"night"}`, c)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"saved":true`) {
		t.Fatal("partial apply reported success")
	}
	b.mu.Lock()
	b.reply = nil
	b.commands = nil
	b.mu.Unlock()
	if err := s.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := s.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.observed(), "|"); got != "STATUS|NIGHT night|STATUS" {
		t.Fatalf("partial apply retry: %s", got)
	}
}

func TestViewerCanWatchAndSelectButCannotChangeAdminSettings(t *testing.T) {
	b := startTestBroker(t)
	cfg := testConfigWithFamily(t, b)
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"username":"other","password":"camera fixture only"}`, `{"username":"admin","password":"viewer fixture only"}`} {
		w := jsonPost(s, "/api/login", body, nil)
		if w.Code != 401 || len(w.Result().Cookies()) != 0 {
			t.Fatal("wrong account verifier accepted")
		}
	}
	w := jsonPost(s, "/api/login", `{"username":"family","password":"viewer fixture only"}`, nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatal("viewer could not sign in")
	}
	c := w.Result().Cookies()[0]
	if w := request(s, "GET", "/api/settings", "", c, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"editable":false`) {
		t.Fatal("viewer given incorrect settings access")
	}
	if w := jsonPost(s, "/api/settings", `{"night":"night"}`, c); w.Code != 403 {
		t.Fatal("viewer changed admin settings")
	}
	if len(b.observed()) != 0 {
		t.Fatal("forbidden settings request reached camera")
	}
	for _, path := range []string{"/", "/api/status", "/api/frame"} {
		if w := request(s, "GET", path, "", c, nil); w.Code != 200 {
			t.Fatalf("viewer cannot view %s", path)
		}
	}
	if w := jsonPost(s, "/api/lens", `{"id":"3"}`, c); w.Code != 200 {
		t.Fatal("viewer cannot switch lens")
	}
	if w := jsonPost(s, "/api/logout", `{}`, c); w.Code != 200 {
		t.Fatal("viewer cannot log out")
	}
	cfg.ViewerUsername = "admin"
	if _, err := newSite(cfg); err == nil {
		t.Fatal("overlapping accounts accepted")
	}
	cfg.ViewerUsername = "family"
	cfg.ViewerSalt = ""
	if _, err := newSite(cfg); err == nil {
		t.Fatal("incomplete viewer verifier accepted")
	}
}

func TestSuccessfulLoginDoesNotResetEarlierFailedAttempts(t *testing.T) {
	s, _, _ := testSite(t)
	for i := 0; i < 5; i++ {
		w := jsonPost(s, "/api/login", `{"username":"admin","password":"bad fixture"}`, nil)
		if w.Code != 401 {
			t.Fatalf("failed login %d returned %d", i, w.Code)
		}
		if i < 4 {
			signIn(t, s)
		}
	}
	if w := jsonPost(s, "/api/login", goodLogin, nil); w.Code != 429 {
		t.Fatal("a valid account cleared prior failures for this client")
	}
}

func TestConfigFileRejectsExplicitInvalidPorts(t *testing.T) {
	path := t.TempDir() + "/web.json"
	for _, body := range []string{`{"httpPort":0}`, `{"httpsPort":0}`, `{"httpsPort":"18443"}`, `{"otherSetting":5}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatalf("invalid config accepted: %s", body)
		}
	}
}

func TestRejectedStartupAcknowledgementDoesNotResendImmediately(t *testing.T) {
	s, b, _ := testSite(t)
	b.mu.Lock()
	b.reply = func(string) string { return brokerReply(200, `{"mode":"always","night":"auto"}`) }
	b.mu.Unlock()
	if err := s.syncSettings(context.Background(), true); err == nil {
		t.Fatal("broker did not confirm requested setting")
	}
	if got := b.observed(); len(got) != 1 || got[0] != "MODE viewers" {
		t.Fatalf("duplicate startup command: %v", got)
	}
}
