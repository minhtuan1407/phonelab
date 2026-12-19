package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testOrigin = "https://192.168.50.55"
	testToken  = "abababababababababababababababababababababababababababababababab"
	goodLogin  = `{"username":"admin","password":"camera fixture only"}`
	testJPEG   = "\xff\xd8\xff\xe0test-only\xff\xd9"
)

// The Android broker is a separate device process. Exercise its real TCP framing here.
type testBroker struct {
	address     string
	mu          sync.Mutex
	commands    []string
	audioPacket []byte
	mode        string
	night       string
	rotation    string
	resolution  string
	zoom        string
	maxFPS      string
	reply       func(string) string
}

func brokerReply(code int, body string) string {
	return fmt.Sprintf("%d %d\n%s", code, len(body), body)
}

func startTestBroker(t *testing.T) *testBroker {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &testBroker{address: ln.Addr().String(), mode: "viewers", night: "auto", rotation: "0", resolution: "480", zoom: "1", maxFPS: "1"}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				in := bufio.NewReader(conn)
				proof, _ := in.ReadString('\n')
				command, _ := in.ReadString('\n')
				if proof != "TOKEN "+testToken+"\n" || !strings.HasSuffix(command, "\n") {
					io.WriteString(conn, brokerReply(403, `{"error":"Access denied"}`))
					return
				}
				command = strings.TrimSuffix(command, "\n")
				var packet []byte
				if fields := strings.Fields(command); len(fields) == 3 && fields[0] == "TALKDATA" {
					n, err := strconv.Atoi(fields[2])
					if err != nil || n < 2 || n > 12800 {
						return
					}
					packet = make([]byte, n)
					if _, err = io.ReadFull(in, packet); err != nil {
						return
					}
				}
				b.mu.Lock()
				if packet != nil {
					b.audioPacket = packet
				}
				b.commands = append(b.commands, command)
				response := ""
				switch {
				case b.reply != nil:
					response = b.reply(command)
				case command == "FRAME":
					response = brokerReply(200, testJPEG)
				case command == "MODE viewers" || command == "MODE always":
					b.mode = strings.TrimPrefix(command, "MODE ")
				case command == "NIGHT auto" || command == "NIGHT day" || command == "NIGHT night":
					b.night = strings.TrimPrefix(command, "NIGHT ")
				case strings.HasPrefix(command, "ROTATE "):
					b.rotation = strings.TrimPrefix(command, "ROTATE ")
				case slices.Contains([]string{"RESOLUTION 480", "RESOLUTION 720", "RESOLUTION 1080", "RESOLUTION 1440", "RESOLUTION 2160", "RESOLUTION max"}, command):
					b.resolution = strings.TrimPrefix(command, "RESOLUTION ")
				case command == "ZOOM 1" || command == "ZOOM 2" || command == "ZOOM 3" || command == "ZOOM 4":
					b.zoom = strings.TrimPrefix(command, "ZOOM ")
				case slices.Contains([]string{"FPS 1", "FPS 2", "FPS 3", "FPS 5", "FPS 15", "FPS 30", "FPS 60"}, command):
					b.maxFPS = strings.TrimPrefix(command, "FPS ")
				case command == "STATUS" || command == "SELECT 0" || command == "SELECT 2" || command == "SELECT 3":
				default:
					response = brokerReply(400, `{"error":"unknown command"}`)
				}
				if response == "" {
					response = b.status()
				}
				b.mu.Unlock()
				io.WriteString(conn, response)
			}()
		}
	}()
	t.Cleanup(func() { ln.Close(); workers.Wait() })
	return b
}

func (b *testBroker) observed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.commands)
}

func (b *testBroker) status() string {
	// This lens reports a lower effective size and zoom even after it accepts higher settings.
	return brokerReply(200, fmt.Sprintf(`{"mode":%q,"night":%q,"rotation":%q,"resolution":%q,"zoom":%q,"maxFps":%q,`+
		`"effectiveResolution":"480","effectiveZoom":"1","nightActive":false,"state":"running","lens":"0"}`,
		b.mode, b.night, b.rotation, b.resolution, b.zoom, b.maxFPS))
}

func testConfig(t *testing.T, b *testBroker) config {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "bridge-token")
	if err := os.WriteFile(tokenFile, []byte(testToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return config{
		Address: "192.168.50.55", ListenAddress: "0.0.0.0", Username: "admin",
		Salt:         "000102030405060708090a0b0c0d0e0f",
		PasswordHash: "e7521d436e7b55999582ca271ddcaeb90865470f0872685a36791e0667c51597",
		Iterations:   210000, Cert: filepath.Join(dir, "cert.pem"), Key: filepath.Join(dir, "key.pem"),
		BridgeAddress: b.address, BridgeTokenFile: tokenFile, SettingsFile: filepath.Join(dir, "mode.json"),
	}
}

func testSite(t *testing.T) (*site, *testBroker, config) {
	t.Helper()
	b := startTestBroker(t)
	cfg := testConfig(t, b)
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, b, cfg
}

func testConfigWithFamily(t *testing.T, b *testBroker) config {
	t.Helper()
	cfg := testConfig(t, b)
	cfg.ViewerUsername = "family"
	cfg.ViewerSalt = "101112131415161718191a1b1c1d1e1f"
	cfg.ViewerPasswordHash = "954924e20224c57cff3fd1c55e5ad840aeb3d8881b72cc62f8ce196e2b3539ef"
	return cfg
}

func request(s *site, method, path, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	r.RemoteAddr = "10.0.2.2:53219"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func jsonPost(s *site, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	return request(s, http.MethodPost, path, body, cookie, map[string]string{
		"Content-Type": "application/json", "X-Camera-Request": "1", "Origin": testOrigin,
	})
}

func signIn(t *testing.T, s *site) *http.Cookie {
	t.Helper()
	return loginCookie(t, s, goodLogin)
}

func loginCookie(t *testing.T, s *site, credentials string) *http.Cookie {
	t.Helper()
	w := jsonPost(s, "/api/login", credentials, nil)
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value == "" {
		t.Fatal("login did not issue one session cookie")
	}
	return cookies[0]
}

func TestCleartextAlwaysRedirectsToFixedRoot(t *testing.T) {
	s, _, _ := testSite(t)
	for _, method := range []string{"GET", "POST", "HEAD"} {
		r := httptest.NewRequest(method, "http://untrusted.example/api/login?secret=discard", strings.NewReader("private"))
		w := httptest.NewRecorder()
		s.redirectHTTP(w, r)
		if w.Code != 303 || w.Header().Get("Location") != testOrigin+"/" || w.Header().Get("Cache-Control") != "no-store" ||
			strings.Contains(w.Body.String(), "secret") || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unexpected cleartext response: %d %v", w.Code, w.Header())
		}
	}
}

func TestLoginAndAssetsDoNotExposeOrWakeCamera(t *testing.T) {
	s, b, _ := testSite(t)
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/", 303}, {"GET", "/login", 200}, {"GET", "/static/app.js", 200}, {"GET", "/static/style.css", 200},
		{"GET", "/api/status", 401}, {"GET", "/api/frame", 401}, {"GET", "/api/settings", 401},
		{"POST", "/api/lens", 401}, {"POST", "/api/settings", 401}, {"POST", "/api/zoom", 401}, {"POST", "/api/logout", 401},
		{"GET", "/static/index.html", 404}, {"GET", "/static/", 404},
	} {
		w := request(s, tc.method, tc.path, "", nil, nil)
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: got %d cache %q", tc.method, tc.path, w.Code, w.Header().Get("Cache-Control"))
		}
		if tc.path == "/" && w.Header().Get("Location") != "/login" {
			t.Errorf("login redirect = %q", w.Header().Get("Location"))
		}
	}
	if commands := b.observed(); len(commands) != 0 {
		t.Errorf("unauthenticated traffic reached broker: %v", commands)
	}
}

func TestSessionProtectsMediaAndLogoutInvalidatesIt(t *testing.T) {
	s, b, _ := testSite(t)
	cookie := signIn(t, s)
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" ||
		cookie.Domain != "" || !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Fatalf("unsafe session attributes: %v", cookie.Name)
	}
	if w := request(s, "GET", "/", "", cookie, nil); w.Code != 200 {
		t.Fatal("viewer not available")
	}
	if w := request(s, "GET", "/api/status", "", cookie, nil); w.Code != 200 || !json.Valid(w.Body.Bytes()) {
		t.Fatal("status unavailable")
	}
	if w := request(s, "GET", "/api/frame", "", cookie, nil); w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != testJPEG {
		t.Fatalf("unexpected frame %d", w.Code)
	}
	for _, id := range []string{"0", "2", "3"} {
		if w := jsonPost(s, "/api/lens", `{"id":"`+id+`"}`, cookie); w.Code != 200 {
			t.Fatalf("lens %s: %d", id, w.Code)
		}
	}
	if got := b.observed(); !slices.Equal(got, []string{"STATUS", "FRAME", "SELECT 0", "SELECT 2", "SELECT 3"}) {
		t.Fatalf("broker commands %v", got)
	}
	w := jsonPost(s, "/api/logout", "{}", cookie)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout did not expire cookie")
	}
	if w := request(s, "GET", "/api/frame", "", cookie, nil); w.Code != 401 {
		t.Fatalf("logged-out cookie returned %d", w.Code)
	}
}

func TestSessionExpiresWithoutViewerTrafficExtendingIt(t *testing.T) {
	s, _, _ := testSite(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	cookie := signIn(t, s)
	now = now.Add(29 * time.Minute)
	if w := request(s, "GET", "/api/status", "", cookie, nil); w.Code != 200 {
		t.Fatal("session expired early")
	}
	now = now.Add(2 * time.Minute)
	if w := request(s, "GET", "/api/status", "", cookie, nil); w.Code != 401 {
		t.Fatal("expired session still active")
	}
}

func TestCheckedFrameUsesViewerLensAndGenerationWithoutSelecting(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	const mismatch = `{"error":"Frame changed","lens":"3","generation":124}`
	b.mu.Lock()
	b.reply = func(cmd string) string {
		switch cmd {
		case "FRAME 0 123", "FRAME 2 0", "FRAME 3 9007199254740991":
			return brokerReply(200, testJPEG)
		case "FRAME 0 122":
			return brokerReply(409, mismatch)
		default:
			return brokerReply(400, `{"error":"unexpected command"}`)
		}
	}
	b.mu.Unlock()
	for _, tc := range []struct {
		query       string
		code        int
		media, body string
	}{
		{"lens=0&generation=123", 200, "image/jpeg", testJPEG},
		{"generation=0&lens=2", 200, "image/jpeg", testJPEG},
		{"lens=3&generation=9007199254740991", 200, "image/jpeg", testJPEG},
		{"lens=0&generation=122", 409, "application/json", mismatch},
	} {
		w := request(s, "GET", "/api/frame?"+tc.query, "", c, nil)
		if w.Code != tc.code || w.Header().Get("Content-Type") != tc.media || w.Body.String() != tc.body || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("checked frame %s returned %d %s", tc.query, w.Code, w.Header().Get("Content-Type"))
		}
	}
	want := []string{"FRAME 0 123", "FRAME 2 0", "FRAME 3 9007199254740991", "FRAME 0 122"}
	if got := b.observed(); !slices.Equal(got, want) {
		t.Fatalf("broker received %v", got)
	}
}

func TestInvalidCheckedFrameNeverFallsBackToAnyLens(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	for _, query := range []string{
		"lens=0", "generation=1", "other=0", "lens=&generation=1", "lens=1&generation=1",
		"lens=0&generation=", "lens=0&generation=-1", "lens=0&generation=3.0", "lens=0&generation=1e2",
		"lens=0&generation=9007199254740992", "lens=0&generation=%2B5", "lens=0&generation=%zz",
		"lens=0&lens=0&generation=1", "lens=0&generation=1&generation=1", "lens=0&generation=1&extra=1",
		"lens=0&generation=1;extra=1", "lens=0&&generation=1",
	} {
		w := request(s, "GET", "/api/frame?"+query, "", c, nil)
		if w.Code != 400 || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("invalid frame pair %s returned %d", query, w.Code)
		}
	}
	if w := request(s, "GET", "/api/frame?lens=0&generation=1", "", nil, nil); w.Code != 401 {
		t.Fatal("unauthenticated checked frame accepted")
	}
	if got := b.observed(); len(got) != 0 {
		t.Fatalf("invalid frame opened the camera: %v", got)
	}
}

func TestRequestValidationHappensBeforeSendingCameraCommands(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	for _, tc := range []struct {
		header, origin, media, body string
		code                        int
	}{
		{"", testOrigin, "application/json", `{"id":"0"}`, 403},
		{"1", "https://elsewhere.example", "application/json", `{"id":"0"}`, 403},
		{"1", "null", "application/json", `{"id":"0"}`, 403},
		{"1", testOrigin, "text/plain", `{"id":"0"}`, 415},
		{"1", testOrigin, "application/json", `{"id":"1"}`, 400},
		{"1", testOrigin, "application/json", `{"id":0}`, 400},
		{"1", testOrigin, "application/json", `{"id":"3","extra":2}`, 400},
		{"1", testOrigin, "application/json", `{"id":"2"}{}`, 400},
		{"1", testOrigin, "application/json", strings.Repeat(" ", 5000) + `{"id":"2"}`, 413},
	} {
		w := request(s, "POST", "/api/lens", tc.body, c, map[string]string{
			"X-Camera-Request": tc.header, "Origin": tc.origin, "Content-Type": tc.media,
		})
		if w.Code != tc.code {
			t.Errorf("validation = %d, want %d; %s", w.Code, tc.code, w.Body)
		}
	}
	r := httptest.NewRequest("GET", "https://untrusted.example/api/frame", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("untrusted Host returned %d", w.Code)
	}
	if w := request(s, "GET", "/api/lens", "", c, nil); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Fatal("wrong lens method accepted")
	}
	if w := request(s, "POST", "/api/login", goodLogin, nil, map[string]string{"Content-Type": "application/json"}); w.Code != 403 {
		t.Fatal("unprotected login")
	}
	if w := request(s, "POST", "/api/logout", "{}", c, map[string]string{"Content-Type": "application/json"}); w.Code != 403 {
		t.Fatal("unprotected logout")
	}
	if got := b.observed(); len(got) != 0 {
		t.Fatalf("invalid requests reached broker: %v", got)
	}
}

func TestFailedLoginsAreThrottledAndWindowEnds(t *testing.T) {
	s, _, _ := testSite(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		w := jsonPost(s, "/api/login", `{"username":"admin","password":"invalid fixture"}`, nil)
		if w.Code != 401 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("attempt %d returned %d", i, w.Code)
		}
	}
	w := jsonPost(s, "/api/login", goodLogin, nil)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("not throttled: %d", w.Code)
	}
	now = now.Add(61 * time.Second)
	signIn(t, s)
}

func TestBrokerFramingRejectsIncompleteAndInvalidReplies(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	for _, tc := range []struct {
		reply  string
		status int
	}{
		{"200 2147483647\n", 502}, {"200 8388609\n", 502}, {"200 -1\n", 502}, {"200 4\n12", 502},
		{"200 2\n{}extra", 502}, {"200 2\r\n{}", 502}, {"099 2\n{}", 502}, {"999 2\n{}", 502},
		{strings.Repeat("0", 500) + "\n{}", 502}, {brokerReply(200, "not a jpeg"), 502},
		{brokerReply(503, `{"error":"camera paused"}`), 503}, {brokerReply(503, "invalid json"), 502},
	} {
		b.mu.Lock()
		b.reply = func(string) string { return tc.reply }
		b.mu.Unlock()
		w := request(s, "GET", "/api/frame", "", c, nil)
		if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json" ||
			!json.Valid(w.Body.Bytes()) || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("malformed/error response: got %d %q", w.Code, w.Body)
		}
	}
}

func TestSettingsSurviveRestartAndReconcileAfterBrokerRestarts(t *testing.T) {
	s, b, cfg := testSite(t)
	c := signIn(t, s)
	if w := request(s, "GET", "/api/settings", "", c, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"viewers"`) {
		t.Fatal("initial mode")
	}
	if w := jsonPost(s, "/api/settings", `{"mode":"invalid"}`, c); w.Code != 400 {
		t.Fatal("invalid mode accepted")
	}
	if w := jsonPost(s, "/api/settings", `{"mode":"always"}`, c); w.Code != 200 {
		t.Fatalf("could not apply mode: %d", w.Code)
	}
	data, err := os.ReadFile(cfg.SettingsFile)
	var saved map[string]string
	if err != nil || json.Unmarshal(data, &saved) != nil || len(saved) != 6 || saved["mode"] != "always" || saved["night"] != "auto" || saved["rotation"] != "0" || saved["resolution"] != "480" || saved["zoom"] != "1" || saved["maxFps"] != "1" {
		t.Fatal("only the five desired camera settings may be saved")
	}
	restored, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.mode = "viewers"
	b.commands = nil
	b.mu.Unlock()
	if err := restored.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := restored.syncSettings(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	want := []string{"STATUS", "MODE always", "STATUS"}
	if got := b.observed(); !slices.Equal(got, want) {
		t.Fatalf("mode reconciliation sent %v", got)
	}
	if w := request(restored, "GET", "/api/status", "", c, nil); w.Code != 401 {
		t.Fatal("session survived a process restart")
	}
}

func TestSettingsFailureDoesNotClaimBrokerAppliedChange(t *testing.T) {
	s, b, cfg := testSite(t)
	c := signIn(t, s)
	b.mu.Lock()
	b.reply = func(string) string { return brokerReply(503, `{"error":"unavailable"}`) }
	b.mu.Unlock()
	w := jsonPost(s, "/api/settings", `{"mode":"always"}`, c)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"saved":true`) {
		t.Fatalf("failed broker change returned %d", w.Code)
	}
	data, err := os.ReadFile(cfg.SettingsFile)
	if err != nil || !strings.Contains(string(data), `"always"`) {
		t.Fatal("desired setting lost on disconnect")
	}
	if err := os.Remove(cfg.SettingsFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cfg.SettingsFile, 0700); err != nil {
		t.Fatal(err)
	}
	before := b.observed()
	w = jsonPost(s, "/api/settings", `{"mode":"viewers"}`, c)
	if w.Code != 500 || !slices.Equal(b.observed(), before) {
		t.Fatalf("storage failure returned %d or changed camera", w.Code)
	}
}
