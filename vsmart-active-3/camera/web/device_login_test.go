package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func devicePage(s *site, path, peer string, cookies []*http.Cookie, headers map[string]string, ctx context.Context) *httptest.ResponseRecorder {
	return deviceRequest(s, "GET", path, "", peer, cookies, headers, ctx)
}

func deviceRequest(s *site, method, path, body, peer string, cookies []*http.Cookie, headers map[string]string, ctx context.Context) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	if ctx != nil {
		r = r.WithContext(ctx)
	}
	r.RemoteAddr = peer
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func deviceSite(t *testing.T, result string) (*site, *testBroker) {
	t.Helper()
	b := startTestBroker(t)
	s, _, _ := testSite(t)
	s.viewers = []*account{{username: "user"}}
	s.devices = &cameraBridge{address: b.address, token: testToken, inFlight: make(chan struct{}, 4)}
	b.mu.Lock()
	b.reply = func(command string) string {
		if command == "PEER 192.168.50.100 49123" {
			return result
		}
		return brokerReply(200, `{"role":"none"}`)
	}
	b.mu.Unlock()
	return s, b
}

func TestAutomaticRolesUseTheVerifiedConnection(t *testing.T) {
	for _, tc := range []struct{ role, editable string }{{"user", "false"}, {"admin", "true"}} {
		t.Run(tc.role, func(t *testing.T) {
			s, b := deviceSite(t, brokerReply(200, `{"role":"`+tc.role+`"}`))
			ctx := withDeviceConnection(context.Background())
			w := devicePage(s, "/", "192.168.50.100:49123", nil, nil, ctx)
			cs := w.Result().Cookies()
			if w.Code != 200 || len(cs) != 1 || cs[0].Name != cookieName || !cs[0].Secure || !cs[0].HttpOnly {
				t.Fatalf("device sign-in returned %d", w.Code)
			}
			if p := devicePage(s, "/playback", "192.168.50.100:49123", cs, nil, ctx); p.Code != 200 {
				t.Fatal("device playback unavailable")
			}
			w = devicePage(s, "/api/settings", "192.168.50.100:49123", cs, nil, ctx)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"editable":`+tc.editable) {
				t.Fatalf("wrong device role: %d %s", w.Code, w.Body)
			}
			headers := map[string]string{"Origin": testOrigin, "Content-Type": "application/json", "X-Camera-Request": "1"}
			w = deviceRequest(s, "POST", "/api/zoom", `{"zoom":"2"}`, "192.168.50.100:49123", cs, headers, ctx)
			checkCaptureSettings(t, w, 200, "480", "2", tc.role == "admin")
			if !slices.Equal(b.observed(), []string{"PEER 192.168.50.100 49123"}) {
				t.Fatalf("same TLS connection rechecked the phone unnecessarily: %v", b.observed())
			}
			for _, peer := range []string{"192.168.50.222:49123", "192.168.50.100:49124"} {
				w = devicePage(s, "/api/settings", peer, cs, map[string]string{"X-Forwarded-For": "192.168.50.100"}, nil)
				if w.Code != 401 {
					t.Fatalf("automatic cookie accepted without its device proof: %d", w.Code)
				}
				w = deviceRequest(s, "POST", "/api/zoom", `{"zoom":"3"}`, peer, cs, headers, nil)
				if w.Code != 401 {
					t.Fatalf("device zoom accepted without proof: %d", w.Code)
				}
			}
		})
	}
}

func TestAutomaticLoginFailsClosedAndIgnoresForwardingHeaders(t *testing.T) {
	for _, response := range []string{brokerReply(200, `{"role":"none"}`), brokerReply(403, `{}`), brokerReply(200, `{"role":"ADMIN"}`), brokerReply(200, `{"role":"admin","extra":true}`), brokerReply(200, `{"role":"none","role":"admin"}`), brokerReply(200, `{"Role":"admin"}`)} {
		s, _ := deviceSite(t, response)
		w := devicePage(s, "/", "192.168.50.100:49123", nil, nil, nil)
		if w.Code != 303 || w.Header().Get("Location") != "/login" || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unexpected sign-in for invalid proof: %d", w.Code)
		}
	}
	s, b := deviceSite(t, brokerReply(200, `{"role":"admin"}`))
	w := devicePage(s, "/", "192.168.50.222:50001", nil, map[string]string{"Forwarded": "for=192.168.50.100", "X-Forwarded-For": "192.168.50.100", "X-Mac-Address": "02:00:00:00:00:02"}, nil)
	if w.Code != 303 || !slices.Equal(b.observed(), []string{"PEER 192.168.50.222 50001"}) {
		t.Fatal("client-supplied identity was trusted")
	}
	for _, headers := range []map[string]string{{"Origin": "https://unrelated.example"}, {"Sec-Fetch-Dest": "image"}, {"Sec-Fetch-Site": "cross-site"}} {
		w = devicePage(s, "/", "192.168.50.100:49123", nil, headers, nil)
		if w.Code == 200 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unexpected device login from %v", headers)
		}
	}
	w = devicePage(s, "/api/settings", "192.168.50.100:49123", nil, nil, nil)
	if w.Code != 401 || len(b.observed()) != 1 {
		t.Fatal("device lookup occurred for a background or untrusted request")
	}
}

func TestDeviceLoginLogoutAndPasswordFallback(t *testing.T) {
	s, _ := deviceSite(t, brokerReply(200, `{"role":"admin"}`))
	w := devicePage(s, "/login", "192.168.50.100:49123", nil, nil, nil)
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatalf("bookmarked login did not recognize device: %d", w.Code)
	}
	active := w.Result().Cookies()[0]
	w = devicePage(s, "/login", "192.168.50.100:49123", []*http.Cookie{active}, nil, nil)
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatal("returning device was prompted again with its active session")
	}
	r := httptest.NewRequest("POST", testOrigin+"/api/logout", strings.NewReader("{}"))
	r.RemoteAddr = "192.168.50.100:49123"
	r.AddCookie(active)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Camera-Request", "1")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, r)
	if out.Code != 200 {
		t.Fatal("logout failed")
	}
	var signedOut *http.Cookie
	for _, c := range out.Result().Cookies() {
		if c.Name != cookieName {
			signedOut = c
		}
	}
	if signedOut == nil {
		t.Fatal("explicit sign-out must leave the login form usable")
	}
	w = devicePage(s, "/login", "192.168.50.100:49123", []*http.Cookie{signedOut}, nil, nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 0 {
		t.Fatal("sign-out immediately logged back in")
	}
	w = devicePage(s, "/api/settings", "192.168.50.100:49123", []*http.Cookie{active}, nil, nil)
	if w.Code != 401 {
		t.Fatal("logged-out cookie retained access")
	}
	w = devicePage(s, "/", "192.168.50.100:49123", []*http.Cookie{signedOut}, nil, nil)
	if w.Code != 200 {
		t.Fatal("new visit to camera should recognize the device")
	}
}

func TestExplicitDeviceLogoutWorksAfterCookieExpiryOrLostProof(t *testing.T) {
	s, _ := deviceSite(t, brokerReply(503, `{}`))
	for _, cookie := range []*http.Cookie{nil, sessionCookie(strings.Repeat("a", 43), 60)} {
		w := jsonPost(s, "/api/logout", "{}", cookie)
		if w.Code != 200 {
			t.Fatalf("sign-out after a lost device session returned %d", w.Code)
		}
		var marker *http.Cookie
		for _, c := range w.Result().Cookies() {
			if c.Name == manualCookieName {
				marker = c
			}
		}
		if marker == nil {
			t.Fatal("sign-out did not preserve manual login")
		}
	}
	if w := request(s, "POST", "/api/logout", "{}", nil, nil); w.Code != 403 || len(w.Result().Cookies()) != 0 {
		t.Fatal("unverified request changed login behavior")
	}
}

func TestDeviceRevocationExpiresOnAnOpenConnection(t *testing.T) {
	s, b := deviceSite(t, brokerReply(200, `{"role":"admin"}`))
	clock := time.Now()
	s.now = func() time.Time { return clock }
	ctx := withDeviceConnection(context.Background())
	const peer = "192.168.50.100:49123"
	w := devicePage(s, "/", peer, nil, nil, ctx)
	cookies := w.Result().Cookies()
	if w.Code != 200 || len(cookies) != 1 {
		t.Fatal("device login failed")
	}
	b.mu.Lock()
	b.reply = func(string) string { return brokerReply(200, `{"role":"user"}`) }
	b.mu.Unlock()
	clock = clock.Add(31 * time.Second)
	w = devicePage(s, "/api/settings", peer, cookies, nil, ctx)
	if w.Code != 401 || len(b.observed()) != 2 {
		t.Fatal("downgraded device kept admin session after proof expired")
	}
}
