package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/terminal"
)

const fixturePassword = "fixture-admin-password"

type fakeController struct {
	calls   atomic.Int32
	fail    bool
	current control.Config
	stale   bool
}

func (c *fakeController) Status(context.Context) (control.RouterStatus, error) {
	if c.fail {
		return control.RouterStatus{}, errors.New("fixture-sensitive-helper-detail")
	}
	s := control.RouterStatus{}
	s.Snapshot.Stale = c.stale
	return s, nil
}
func (c *fakeController) Settings(context.Context) (control.Config, error) { return c.current, nil }
func (c *fakeController) Submit(_ context.Context, a control.Action) (control.Operation, error) {
	c.calls.Add(1)
	if c.fail {
		return control.Operation{}, errors.New("fixture-sensitive-helper-detail")
	}
	return control.Operation{ID: strings.Repeat("a", 32), Kind: a.Kind, State: "queued"}, nil
}
func (c *fakeController) Logs(context.Context) (control.LogReport, error) {
	return control.LogReport{Text: "bounded fixture log"}, nil
}

func validConfig() control.Config {
	return control.Config{Version: 1, WiFi: control.WiFi{SSID: "UFI-Test", Password: "fixture-wifi-secret", Channel: 1}, Cellular: control.Cellular{AutoConfig: true, Password: "fixture-cell-secret"}}
}

type testSite struct {
	server     *httptest.Server
	client     *http.Client
	controller *fakeController
	clock      *atomic.Int64
}

func newSite(t *testing.T, open ...func(context.Context, terminal.Size) (terminal.Session, error)) *testSite {
	t.Helper()
	hash, err := HashPassword(fixturePassword)
	if err != nil {
		t.Fatal(err)
	}
	clock := new(atomic.Int64)
	clock.Store(time.Now().UnixNano())
	controller := &fakeController{current: validConfig()}
	config := Config{Username: "admin", Credential: hash, Controller: controller, Now: func() time.Time { return time.Unix(0, clock.Load()) }}
	if len(open) != 0 {
		config.OpenTerminal = open[0]
	}
	handler, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	return &testSite{server, client, controller, clock}
}

func (s *testSite) request(t *testing.T, method, path, body, csrf, origin string) (int, http.Header, []byte) {
	t.Helper()
	r, err := http.NewRequest(method, s.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	response, err := s.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, data
}

func (s *testSite) login(t *testing.T) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": fixturePassword})
	status, _, data := s.request(t, "POST", "/api/login", string(body), "", s.server.URL)
	if status != 200 {
		t.Fatalf("login: %d %s", status, data)
	}
	var r struct {
		CSRFToken string `json:"csrf_token"`
	}
	if json.Unmarshal(data, &r) != nil || r.CSRFToken == "" {
		t.Fatal("missing CSRF token")
	}
	return r.CSRFToken
}

func TestUnauthorizedChangesNeverReachHelper(t *testing.T) {
	s := newSite(t)
	body, _ := json.Marshal(validConfig())
	status, _, _ := s.request(t, "POST", "/api/settings", string(body), "", s.server.URL)
	if status != 401 || s.controller.calls.Load() != 0 {
		t.Fatal("unauthorized controller access")
	}
}

func TestLoginUsesProtectedCookieAndOmitsPassword(t *testing.T) {
	s := newSite(t)
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": fixturePassword})
	status, headers, data := s.request(t, "POST", "/api/login", string(body), "", s.server.URL)
	cookie := headers.Get("Set-Cookie")
	if status != 200 || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "SameSite=Strict") || bytes.Contains(data, []byte(fixturePassword)) {
		t.Fatal("unsafe login response")
	}
}

func TestCSRFAndCrossOriginChangesAreRejected(t *testing.T) {
	s := newSite(t)
	token := s.login(t)
	body, _ := json.Marshal(validConfig())
	for _, c := range []struct{ token, origin string }{{"", s.server.URL}, {"wrong", s.server.URL}, {token, "https://untrusted.invalid"}} {
		status, _, _ := s.request(t, "POST", "/api/settings", string(body), c.token, c.origin)
		if status != 403 {
			t.Fatalf("CSRF/origin accepted: %d", status)
		}
	}
	if s.controller.calls.Load() != 0 {
		t.Fatal("rejected request reached helper")
	}
}

func TestAcceptedActionRemainsQueued(t *testing.T) {
	s := newSite(t)
	token := s.login(t)
	body, _ := json.Marshal(validConfig())
	status, _, data := s.request(t, "POST", "/api/settings", string(body), token, s.server.URL)
	if status != 202 || s.controller.calls.Load() != 1 || !bytes.Contains(data, []byte(`"state":"queued"`)) {
		t.Fatalf("%d %s", status, data)
	}
}

func TestSessionsExpireAndLogoutRevokesThem(t *testing.T) {
	s := newSite(t)
	token := s.login(t)
	s.clock.Add(int64(31 * time.Minute))
	status, _, _ := s.request(t, "GET", "/api/status", "", "", "")
	if status != 401 {
		t.Fatal("expired session accepted")
	}
	token = s.login(t)
	status, _, _ = s.request(t, "POST", "/api/logout", "{}", token, s.server.URL)
	if status != 200 {
		t.Fatal("logout failed")
	}
	status, _, _ = s.request(t, "GET", "/api/status", "", "", "")
	if status != 401 {
		t.Fatal("logged-out session accepted")
	}
}

func TestNormalConfigurationAndExportOmitPasswords(t *testing.T) {
	s := newSite(t)
	s.login(t)
	for _, path := range []string{"/api/settings", "/api/configuration"} {
		status, _, data := s.request(t, "GET", path, "", "", "")
		if status != 200 || bytes.Contains(data, []byte("fixture-wifi-secret")) || bytes.Contains(data, []byte("fixture-cell-secret")) {
			t.Fatalf("private settings disclosed: %d", status)
		}
	}
}

func TestInvalidImportsAndCommandsNeverReachHelper(t *testing.T) {
	s := newSite(t)
	token := s.login(t)
	for _, body := range []string{`{"version":1,"command":"reboot"}`, `{} {}`, strings.Repeat(" ", 20000)} {
		status, _, _ := s.request(t, "POST", "/api/configuration", body, token, s.server.URL)
		if status != 400 && status != 413 {
			t.Fatalf("invalid import accepted: %d", status)
		}
	}
	status, _, _ := s.request(t, "POST", "/api/action", `{"kind":"exec","command":"unsafe"}`, token, s.server.URL)
	if status != 400 || s.controller.calls.Load() != 0 {
		t.Fatal("unsafe action reached helper")
	}
}

func TestHelperFailureAndStaleStatusAreExplicit(t *testing.T) {
	s := newSite(t)
	s.login(t)
	s.controller.stale = true
	status, _, data := s.request(t, "GET", "/api/status", "", "", "")
	if status != 200 || !bytes.Contains(data, []byte(`"stale":true`)) {
		t.Fatal("stale data disguised")
	}
	s.controller.fail = true
	status, _, data = s.request(t, "GET", "/api/status", "", "", "")
	if status != 503 || bytes.Contains(data, []byte("fixture-sensitive-helper-detail")) {
		t.Fatal("helper failure hidden or leaked")
	}
}

func TestLoginRateLimitIsBounded(t *testing.T) {
	s := newSite(t)
	var status int
	for i := 0; i < 8; i++ {
		status, _, _ = s.request(t, "POST", "/api/login", `{"username":"admin","password":"wrong-password"}`, "", s.server.URL)
	}
	if status != 429 {
		t.Fatal("login attempts not limited")
	}
}

func TestCredentialContainsOnlySaltedDerivation(t *testing.T) {
	c, err := HashPassword(fixturePassword)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Verify(fixturePassword) || c.Verify("wrong") {
		t.Fatal("password verification failed")
	}
	data, _ := json.Marshal(c)
	if bytes.Contains(data, []byte(fixturePassword)) {
		t.Fatal("raw password stored")
	}
}

func TestCellularAllowanceActionIsFixedAndProtected(t *testing.T) {
	s := newSite(t)
	body := `{"kind":"cellular_balance"}`
	status, _, _ := s.request(t, "POST", "/api/action", body, "", s.server.URL)
	if status != 401 {
		t.Fatalf("unauthenticated allowance accepted: %d", status)
	}
	token := s.login(t)
	status, _, _ = s.request(t, "POST", "/api/action", body, "", s.server.URL)
	if status != 403 {
		t.Fatalf("allowance accepted without CSRF: %d", status)
	}
	for _, invalid := range []string{`{"kind":"cellular_balance","code":"*123#"}`, `{"kind":"cellular_balance","transaction_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, `{"kind":"cellular_balance","config":{}}`} {
		status, _, _ = s.request(t, "POST", "/api/action", invalid, token, s.server.URL)
		if status != 400 {
			t.Fatalf("non-fixed allowance accepted: %d", status)
		}
	}
	if s.controller.calls.Load() != 0 {
		t.Fatal("rejected request reached helper")
	}
	status, _, data := s.request(t, "POST", "/api/action", body, token, s.server.URL)
	if status != 202 || !bytes.Contains(data, []byte(`"kind":"cellular_balance"`)) || !bytes.Contains(data, []byte(`"state":"queued"`)) {
		t.Fatalf("%d %s", status, data)
	}
}
