package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func cameraWithDNS(t *testing.T, name string) *site {
	t.Helper()
	cfg := testConfig(t, startTestBroker(t))
	cfg.HTTPPort, cfg.HTTPSPort = 18080, 18443
	data, err := json.Marshal(map[string]string{"dnsName": name})
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeObject(data, &cfg); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCameraDNSLoginRequiresTheOriginOfTheRequestedHost(t *testing.T) {
	s := cameraWithDNS(t, "camera.lab.example.org")
	for _, tc := range []struct {
		host   string
		origin string
		code   int
	}{
		{"camera.lab.example.org", "https://camera.lab.example.org", 200},
		{"camera.lab.example.org:443", "https://camera.lab.example.org", 200},
		{"camera.lab.example.org", "https://camera.lab.example.org:443", 200},
		{"CAMERA.LAB.EXAMPLE.ORG", "https://camera.lab.example.org", 200},
		{"192.168.50.55:443", "https://192.168.50.55", 200},
		{"camera.lab.example.org", "https://192.168.50.55", 403},
		{"192.168.50.55", "https://camera.lab.example.org", 403},
		{"camera.lab.example.org", "http://camera.lab.example.org", 403},
		{"camera.lab.example.org", "https://camera.lab.example.org:18443", 403},
		{"camera.lab.example.org", "https://camera.lab.example.org/path", 403},
		{"camera.lab.example.org:80", "https://camera.lab.example.org", 403},
		{"camera.lab.example.org:18443", "https://camera.lab.example.org", 403},
		{"other.camera", "https://other.camera", 403},
		{"camera.lab.example.org.example", "https://camera.lab.example.org.example", 403},
	} {
		req := httptest.NewRequest("POST", "https://"+tc.host+"/api/login", strings.NewReader(goodLogin))
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("X-Camera-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != tc.code || (len(w.Result().Cookies()) == 1) != (tc.code == 200) {
			t.Errorf("login Host %q Origin %q returned %d, want %d", tc.host, tc.origin, w.Code, tc.code)
		}
	}
}

func TestCameraHTTPRedirectPreservesAcceptedHomeAddress(t *testing.T) {
	s := cameraWithDNS(t, "camera.lab.example.org")
	for _, tc := range []struct{ host, location string }{
		{"camera.lab.example.org", "https://camera.lab.example.org/"},
		{"camera.lab.example.org:80", "https://camera.lab.example.org/"},
		{"192.168.50.55", "https://192.168.50.55/"},
		{"192.168.50.55:80", "https://192.168.50.55/"},
		{"192.168.50.55:443", "https://camera.lab.example.org/"},
		{"192.168.50.55:18080", "https://camera.lab.example.org/"},
		{"other.camera", "https://camera.lab.example.org/"},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+"/api/login?discard=1", nil)
		w := httptest.NewRecorder()
		s.redirectHTTP(w, r)
		if w.Code != 303 || w.Header().Get("Location") != tc.location {
			t.Errorf("Host %q redirect %d %q, want 303 %q", tc.host, w.Code, w.Header().Get("Location"), tc.location)
		}
	}
}

func TestCameraVPNAddressSupportsLoginWithItsOwnOrigin(t *testing.T) {
	cfg := testConfig(t, startTestBroker(t))
	if err := decodeObject([]byte(`{"dnsName":"camera.lab.example.org","vpnAddress":"10.77.0.9"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, origin string
		code         int
	}{
		{"10.77.0.9", "https://10.77.0.9", 200},
		{"10.77.0.9:443", "https://10.77.0.9", 200},
		{"10.77.0.9", "https://camera.lab.example.org", 403},
		{"10.77.0.9", "https://192.168.50.55", 403},
		{"10.77.0.9:18443", "https://10.77.0.9:18443", 403},
		{"10.77.0.10", "https://10.77.0.10", 403},
	} {
		req := httptest.NewRequest("POST", "https://"+tc.host+"/api/login", strings.NewReader(goodLogin))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Camera-Request", "1")
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != tc.code || (len(w.Result().Cookies()) == 1) != (tc.code == 200) {
			t.Errorf("Host %q Origin %q returned %d, want %d", tc.host, tc.origin, w.Code, tc.code)
		}
	}
}

func TestCameraAliasIsOptionalAndOnlyTheConfiguredNameIsAllowed(t *testing.T) {
	for _, tc := range []struct {
		configured string
		host       string
		code       int
	}{
		{"", "192.168.50.55", 200},
		{"", "10.77.0.9", 403},
		{"", "camera.lab.example.org", 403},
		{"camera.home.arpa", "camera.home.arpa", 200},
		{"camera.home.arpa", "camera.lab.example.org", 403},
	} {
		s := cameraWithDNS(t, tc.configured)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://"+tc.host+"/login", nil))
		if w.Code != tc.code {
			t.Errorf("DNS %q accepted Host %q with %d, want %d", tc.configured, tc.host, w.Code, tc.code)
		}
	}
}

func TestCameraDNSConfigRejectsNonHostnames(t *testing.T) {
	cfg := testConfig(t, startTestBroker(t))
	for _, name := range []string{
		"https://camera.lab.example.org", "camera.lab.example.org:443", "other@camera.lab.example.org", "*.camera.lab.example.org",
		"192.168.50.56", "home..camera", "home-.camera", "camera.lab.example.org/", strings.Repeat("x", 64) + ".camera",
	} {
		cfg.DNSName = name
		if _, err := newSite(cfg); err == nil {
			t.Errorf("accepted DNS configuration %q", name)
		}
	}
}

func TestCameraVPNConfigRequiresAPrivateIPv4Address(t *testing.T) {
	cfg := testConfig(t, startTestBroker(t))
	for _, address := range []string{"198.51.100.53", "127.0.0.1", "169.254.1.1", "10.77.0.9/32", "10.77.0.9:443"} {
		cfg.VPNAddress = address
		if err := cfg.prepare(); err == nil {
			t.Errorf("accepted VPN address %q", address)
		}
	}
}
