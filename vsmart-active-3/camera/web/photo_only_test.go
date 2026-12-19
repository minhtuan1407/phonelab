package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPhotoOnlyRejectsCameraAndKeepsLocalPhotos(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	cert := &tls.Certificate{}
	clear, secure := photoOnlyServers(next, func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return cert, nil
	})
	for _, name := range []string{cameraHost, "192.168.50.55", "10.77.0.9", "", "example.org", immichHost} {
		c, err := secure.TLSConfig.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		if name == immichHost {
			if c != cert || err != nil {
				t.Fatal("photo certificate unavailable")
			}
		} else if c != nil || err == nil {
			t.Errorf("unexpected TLS certificate for %q", name)
		}
	}
	for _, tc := range []struct {
		host, sni, peer string
		plain, tls      int
	}{
		{cameraHost, cameraHost, "192.168.50.23:1234", 404, 404},
		{"192.168.50.55", "", "192.168.50.23:1234", 404, 404},
		{"10.77.0.9", "", "10.77.0.1:1234", 404, 404},
		{cameraHost, immichHost, "192.168.50.23:1234", 404, 421},
		{immichHost, immichHost, "192.168.50.23:1234", 303, 204},
		{immichHost, immichHost, "10.77.0.1:1234", 404, 403},
	} {
		p := httptest.NewRequest("GET", "http://"+tc.host+"/api/status", nil)
		p.RemoteAddr = tc.peer
		w := httptest.NewRecorder()
		clear.Handler.ServeHTTP(w, p)
		if w.Code != tc.plain || (tc.plain == 303 && w.Header().Get("Location") != "https://"+immichHost+"/") {
			t.Errorf("HTTP %+v got %d", tc, w.Code)
		}
		// The photo proxy sets connection deadlines on a real response writer.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Host, r.RemoteAddr = tc.host, tc.peer
			r.TLS = &tls.ConnectionState{ServerName: tc.sni}
			secure.Handler.ServeHTTP(w, r)
		}))
		resp, err := server.Client().Get(server.URL + "/api/status")
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		resp.Body.Close()
		server.Close()
		if resp.StatusCode != tc.tls {
			t.Errorf("HTTPS %+v got %d", tc, resp.StatusCode)
		}
	}
}
