package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func checkViewerLanguage(t *testing.T, w *httptest.ResponseRecorder, lang string) {
	t.Helper()
	if w.Code != 200 || w.Header().Get("Content-Language") != lang || !strings.Contains(w.Body.String(), `<html lang="`+lang+`">`) {
		t.Fatalf("expected %s page, status %d, language header %q", lang, w.Code, w.Header().Get("Content-Language"))
	}
}

func TestRoleSelectsViewerLanguageBeforeScriptsRun(t *testing.T) {
	b := startTestBroker(t)
	s, err := newSite(testConfigWithFamily(t, b))
	if err != nil {
		t.Fatal(err)
	}
	admin, family := signIn(t, s), loginCookie(t, s, familyLogin)
	for _, tc := range []struct {
		cookie *http.Cookie
		lang   string
	}{{admin, "en"}, {family, "vi"}} {
		h := map[string]string{"Accept-Language": "fr", "X-Role": "admin"}
		w := request(s, "GET", "/", "", tc.cookie, h)
		checkViewerLanguage(t, w, tc.lang)
		head := request(s, "HEAD", "/", "", tc.cookie, h)
		if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) || head.Header().Get("Content-Language") != tc.lang {
			t.Error("wrong HEAD metadata for signed-in page")
		}
	}
	for _, tc := range []struct{ role, lang string }{{"admin", "en"}, {"user", "vi"}} {
		enrolled, _ := deviceSite(t, brokerReply(200, fmt.Sprintf(`{"role":%q}`, tc.role)))
		response := devicePage(enrolled, "/", "192.168.50.100:49123", nil, nil, nil)
		checkViewerLanguage(t, response, tc.lang)
		if len(response.Result().Cookies()) != 1 {
			t.Error("enrolled page did not issue a session")
		}
	}
}

func TestLightIsAnAuthenticatedLiveControlForBothRoles(t *testing.T) {
	b := startTestBroker(t)
	s, err := newSite(testConfigWithFamily(t, b))
	if err != nil {
		t.Fatal(err)
	}
	family, admin := loginCookie(t, s, familyLogin), signIn(t, s)
	b.mu.Lock()
	b.reply = func(cmd string) string {
		if cmd == "LIGHT on" {
			return brokerReply(200, `{"light":"starting","lightAvailable":true}`)
		}
		if cmd == "LIGHT off" {
			return brokerReply(200, `{"light":"off","lightAvailable":true}`)
		}
		return brokerReply(400, `{"error":"unexpected command"}`)
	}
	b.mu.Unlock()
	headers := map[string]string{"Origin": testOrigin, "X-Camera-Request": "1", "Content-Type": "application/json"}
	for _, tc := range []struct {
		cookie      *http.Cookie
		state, want string
	}{{family, "on", "starting"}, {admin, "off", "off"}} {
		w := request(s, "POST", "/api/light", `{"state":"`+tc.state+`"}`, tc.cookie, headers)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"light":"`+tc.want+`"`) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("light reply %d %s", w.Code, w.Body.String())
		}
	}
	if !slices.Equal(b.observed(), []string{"LIGHT on", "LIGHT off"}) {
		t.Fatal("light changed unrelated settings")
	}
	checks := []struct {
		path, method, body string
		cookie             *http.Cookie
		headers            map[string]string
		code               int
	}{
		{"/api/light", "POST", `{"state":"on"}`, nil, headers, 401},
		{"/api/light", "GET", "", admin, nil, 405},
		{"/api/light", "POST", `{"state":"on"}`, family, nil, 403},
		{"/api/light", "POST", `{"state":"on"}`, family, map[string]string{"Origin": "https://different.example", "X-Camera-Request": "1", "Content-Type": "application/json"}, 403},
		{"/api/light", "POST", `{"state":"on","mode":"always"}`, admin, headers, 400},
		{"/api/light", "POST", `{"state":"toggle"}`, admin, headers, 400},
		{"/api/light", "POST", `{"state":true}`, admin, headers, 400},
		{"/api/light?state=on", "POST", `{}`, admin, headers, 400},
	}
	for _, tc := range checks {
		if w := request(s, tc.method, tc.path, tc.body, tc.cookie, tc.headers); w.Code != tc.code {
			t.Errorf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.code)
		}
	}
	if len(b.observed()) != 2 {
		t.Fatal("rejected inputs reached the handset")
	}
}
