package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The real browser uses an isolated HTTPS origin. All requests are intercepted
// by Playwright and sent to this loopback fixture, never to a live camera.
func TestBrowserTravel(t *testing.T) {
	if os.Getenv("CAMERA_BROWSER_TEST") != "1" {
		t.Skip("set CAMERA_BROWSER_TEST=1 with camera/ui-tests dependencies installed")
	}
	s, _ := browserFixture(t, "user")
	s.trustedNetwork.ip = netip.MustParseAddr("198.51.100.22")
	s.trustedNetwork.until = s.now().Add(time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.TLS = &tls.ConnectionState{}
		r.Host = cameraHost
		r.RemoteAddr = homePeer
		route := r.Header.Get("X-Fixture-Route")
		if route == "guest" {
			r.Header.Set("X-Real-IP", "198.51.100.22:45678")
			r.Header.Set("X-Forwarded-For", "198.51.100.22")
		}
		if route == "public" || route == "guest" {
			r.RemoteAddr = proxyPeer
			r.Host = s.cfg.VPNAddress
			if r.Header.Get("Origin") == "https://"+cameraHost {
				r.Header.Set("Origin", "https://"+r.Host)
			}
		}
		r.Header.Del("X-Fixture-Route")
		s.ServeHTTP(w, r)
	}))
	defer server.Close()
	cmd := exec.Command("node", "../ui-tests/browser-travel.cjs", server.URL)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser test: %v\n%s", err, out)
	}
}
