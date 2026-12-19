package main

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func testNamedAccounts(t *testing.T) config {
	t.Helper()
	cfg := testConfig(t, startTestBroker(t))
	for _, name := range []string{"one", "two"} {
		salt := []byte("fixture salt for " + name)
		hash, err := pbkdf2.Key(sha256.New, name+" fixture", salt, cfg.Iterations, 32)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Viewers = append(cfg.Viewers, viewerConfig{name, hex.EncodeToString(salt), hex.EncodeToString(hash)})
	}
	return cfg
}

func TestSavedLogins(t *testing.T) {
	cfg := testNamedAccounts(t)
	start := func() *site {
		s, err := newSite(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := start()
	first := s.now()
	if jsonPost(s, "/api/login", familyLogin, nil).Code != 401 || jsonPost(s, "/api/login", `{"username":"one","password":"two fixture"}`, nil).Code != 401 {
		t.Fatal("retired login or wrong account accepted")
	}
	var cookies []*http.Cookie
	for _, login := range []string{goodLogin, `{"username":"one","password":"one fixture"}`, `{"username":"two","password":"two fixture"}`} {
		w := jsonPost(s, "/api/login", strings.TrimSuffix(login, "}")+`,"remember":"1"}`, nil)
		if w.Code != 200 {
			t.Fatalf("login status %d", w.Code)
		}
		c := w.Result().Cookies()[0]
		if c.MaxAge != 31536000 || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
			t.Fatal("invalid cookie policy")
		}
		cookies = append(cookies, c)
	}
	raw, err := os.ReadFile(s.rememberedPath())
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.rememberedPath())
	if err != nil || info.Mode().Perm() != 0600 || strings.Contains(string(raw), "fixture") || strings.Contains(string(raw), cfg.PasswordHash) {
		t.Fatal("unsafe login registry")
	}
	s = start()
	s.now = func() time.Time { return first.Add(364 * 24 * time.Hour) }
	for i, c := range cookies {
		if strings.Contains(string(raw), c.Value) {
			t.Fatal("raw credential saved")
		}
		response := request(s, "GET", "/api/settings", "", c, nil)
		if response.Code != 200 || strings.Contains(response.Body.String(), `"editable":true`) != (i == 0) {
			t.Fatalf("incorrect restored role %d", i)
		}
	}
	s.now = func() time.Time { return first.Add(rememberedTTL + time.Minute) }
	if request(s, "GET", "/api/settings", "", cookies[0], nil).Code != 401 {
		t.Fatal("saved access extended")
	}
	s = start()
	if jsonPost(s, "/api/logout", "{}", cookies[1]).Code != 200 {
		t.Fatal("logout")
	}
	cfg.Viewers[1].PasswordHash = strings.Repeat("ab", 32)
	s = start()
	for i, c := range cookies {
		if (request(s, "GET", "/api/settings", "", c, nil).Code == 200) != (i == 0) {
			t.Fatal("wrong logout or password rotation behavior")
		}
	}
	if jsonPost(s, "/api/login", strings.TrimSuffix(goodLogin, "}")+`,"remember":"yes"}`, nil).Code != 400 {
		t.Fatal("unexpected persistence option accepted")
	}
	cfg.Viewers[1].Username = cfg.Viewers[0].Username
	if _, err = newSite(cfg); err == nil {
		t.Fatal("duplicate viewers accepted")
	}
	cfg.Viewers[1].Username = cfg.Username
	if _, err = newSite(cfg); err == nil {
		t.Fatal("administrator conflict accepted")
	}
}

func TestDeviceAccessDoesNotSaveLogin(t *testing.T) {
	s, _ := browserFixture(t, "user")
	r := browserCall(s, homePeer, "/", nil, nil)
	if r.Code != 200 || r.Result().Cookies()[0].MaxAge != 1800 {
		t.Fatal("automatic session duration changed")
	}
	if _, err := os.Stat(s.rememberedPath()); !os.IsNotExist(err) {
		t.Fatal("device session persisted")
	}
}
