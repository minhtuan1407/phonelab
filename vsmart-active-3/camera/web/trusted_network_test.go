package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestTrustedNetworkGateway(t *testing.T) {
	const enrolled = "02:00:00:aa:bb:cc"
	row := "192.168.50.1 0x1 0x2 " + enrolled + " * wlan0\n"
	if !trustedGateway(enrolled+"\n", row) {
		t.Fatal("matching router refused")
	}
	for _, bad := range []string{"", row + row, strings.Replace(row, "wlan0", "other", 1), strings.Replace(row, "0x2", "0x0", 1), strings.Replace(row, "aa:bb", "ab:bc", 1)} {
		if trustedGateway(enrolled, bad) {
			t.Fatal("unverified gateway accepted")
		}
	}
}

func TestTrustedNetworkPeerAndGuest(t *testing.T) {
	s, _ := browserFixture(t, "admin")
	const home = "198.51.100.22"
	const other = "203.0.113.12"
	now := time.Now()
	s.now = func() time.Time { return now }
	call := func(method, path, peer, client, xff string, cs []*http.Cookie, nonce string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://10.77.0.9"+path, nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Real-IP", client+":43212")
		r.Header.Set("X-Forwarded-For", xff)
		if nonce != "" {
			r.Header.Set("X-Camera-Check", nonce)
		}
		for _, c := range cs {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, w.Code, want)
		}
		return w
	}
	call("GET", "/", proxyPeer, home, home, nil, "", 303)
	s.trustedNetwork.nonce = "one-check"
	call("HEAD", "/api/trusted-network-check", proxyPeer, home, home, nil, "wrong", 404)
	probe := call("HEAD", "/api/trusted-network-check", proxyPeer, home, home, nil, "one-check", 204)
	if probe.Header().Get("X-Camera-Address") != home || s.trustedNetwork.ip.IsValid() {
		t.Fatal("incoming request authorized itself")
	}
	s.trustedNetwork.ip = netip.MustParseAddr(home)
	s.trustedNetwork.until = now.Add(45 * time.Second)
	for _, bad := range [][3]string{{"10.77.0.2:4321", home, home}, {"192.168.50.94:4567", home, home}, {proxyPeer, home, other}, {proxyPeer, other, home}, {proxyPeer, other, other}, {proxyPeer, home, home + ", " + other}} {
		call("GET", "/", bad[0], bad[1], bad[2], nil, "", 303)
	}
	guest := call("GET", "/", proxyPeer, home, home, nil, "", 200)
	if strings.Contains(guest.Body.String(), `video-only`) || !strings.Contains(guest.Body.String(), `content="resume"`) {
		t.Fatal("missing guest interface")
	}
	cs := guest.Result().Cookies()
	call("GET", "/api/history", proxyPeer, home, home, cs, "", 403)
	call("HEAD", "/api/history/1797223253088-60187-a.mp4", proxyPeer, home, home, cs, "", 403)
	call("GET", "/playback", proxyPeer, home, home, cs, "", 303)
	call("GET", "/history-login", proxyPeer, home, home, cs, "", 200)
	if cs[0].MaxAge != 1800 {
		t.Fatal("IP-only sign-in lifetime changed")
	}
	settings := call("GET", "/api/settings", proxyPeer, home, home, cs, "", 200)
	if !strings.Contains(settings.Body.String(), `"editable":false`) {
		t.Fatal("guest may edit")
	}
	// Viewer requests reach the normal handler. The fake camera confirms
	// lens access, and the admin-only write stays blocked.
	post := func(path, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://10.77.0.9"+path, strings.NewReader(body))
		r.RemoteAddr = proxyPeer
		r.Header.Set("X-Real-IP", home+":43212")
		r.Header.Set("X-Forwarded-For", home)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Camera-Request", "1")
		for _, cookie := range cs {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d want %d", path, w.Code, want)
		}
	}
	post("/api/settings", `{"night":"day"}`, 403)
	post("/api/lens", `{"id":"2"}`, 200)
	call("GET", "/api/audio/listen", proxyPeer, home, home, cs, "", 405)
	call("GET", "/api/settings", proxyPeer, other, other, cs, "", 401)
	call("GET", "/api/settings", homePeer, home, home, cs, "", 401)
	call("GET", "/api/settings", proxyPeer, home, home, cs, "", 200)
	now = now.Add(45 * time.Second)
	call("GET", "/api/settings", proxyPeer, home, home, cs, "", 401)
	call("GET", "/", proxyPeer, home, home, nil, "", 303)
}
