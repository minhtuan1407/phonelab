package main

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestLANSitesSeparateHostAndSNI(t *testing.T) {
	handler := lanHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatal("unexpected proxy") }), netip.MustParsePrefix("192.168.50.0/24"))
	for _, tc := range []struct {
		host, sni string
		code      int
	}{
		{cameraHost, cameraHost, 204}, {"192.168.50.55", "", 204}, {"10.77.0.9", "", 204},
		{cameraHost, "", 421}, {immichHost, cameraHost, 421}, {cameraHost, immichHost, 421}, {"10.77.0.9", immichHost, 421}, {immichHost, "", 421},
	} {
		r := httptest.NewRequest("GET", "https://"+tc.host+"/", nil)
		r.RemoteAddr = "192.168.50.53:54321"
		r.TLS.ServerName = tc.sni
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s/%s got %d want %d", tc.host, tc.sni, w.Code, tc.code)
		}
	}
}

func TestLANRejectsVPNProxyRequests(t *testing.T) {
	h := lanHandler(http.NotFoundHandler(), http.NotFoundHandler(), netip.MustParsePrefix("192.168.50.0/24"))
	for _, host := range []string{cameraHost, immichHost} {
		r := httptest.NewRequest("GET", "https://"+host+"/", nil)
		r.RemoteAddr = "10.77.0.2:1043"
		r.Header.Set("X-Forwarded-For", "192.168.50.53")
		r.TLS.ServerName = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s allowed VPN through LAN proxy: %d", host, w.Code)
		}
	}
}
func TestLANImmichProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != immichHost || r.URL.RequestURI() != "/api/assets?x=1" || r.Header.Get("X-Forwarded-Host") != immichHost || r.Header.Get("X-Forwarded-Proto") != "https" || r.Header.Get("X-Forwarded-For") != "127.0.0.1" || r.Header.Get("X-Real-IP") != "127.0.0.1" || r.Header.Get("Range") != "bytes=0-15" {
			t.Error("bad upstream request")
		}
		io.Copy(w, r.Body)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	for _, h2 := range []bool{false, true} {
		server := httptest.NewUnstartedServer(lanHandler(http.NotFoundHandler(), immichProxy(u), netip.MustParsePrefix("127.0.0.0/8")))
		server.EnableHTTP2 = h2
		server.StartTLS()
		defer server.Close()
		tr := server.Client().Transport.(*http.Transport)
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, ServerName: immichHost} // ephemeral local test server
		req, _ := http.NewRequest("POST", server.URL+"/api/assets?x=1", strings.NewReader("upload"))
		req.Host = immichHost
		req.Header.Set("X-Forwarded-For", "192.0.2.3")
		req.Header.Set("X-Real-IP", "192.0.2.3")
		req.Header.Set("Range", "bytes=0-15")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(b) != "upload" || (resp.ProtoMajor == 2) != h2 {
			t.Errorf("h2=%v %v %s %q %v", h2, resp.Proto, resp.Status, b, err)
		}
	}
}
