package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPEntryRedirectsToHTTPSPreservingPathAndQuery(t *testing.T) {
	for _, host := range []string{"192.0.2.44", "example-router.local", "localhost", "[::1]"} {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+":80/settings%20page?view=wifi", nil)
		r.Header.Set("X-Forwarded-Host", "untrusted.invalid")
		w := httptest.NewRecorder()
		HTTPSRedirect(w, r)
		if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://"+host+"/settings%20page?view=wifi" {
			t.Fatal("HTTP entry lost its local destination, path or query")
		}
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("plaintext entry issued an authentication cookie")
		}
	}
}

func TestHTTPEntryRejectsPlaintextMutations(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://192.0.2.44/api/login", strings.NewReader(`{"password":"fixture-only"}`))
	w := httptest.NewRecorder()
	HTTPSRedirect(w, r)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("plaintext entry accepted or replayed a login request")
	}
}

func TestHTTPEntryRejectsUnrelatedHostnames(t *testing.T) {
	for _, host := range []string{"untrusted.invalid", "", "0.0.0.0", "bad:port:value"} {
		r := httptest.NewRequest(http.MethodGet, "http://192.0.2.44/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		HTTPSRedirect(w, r)
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Fatal("invalid redirect authority accepted")
		}
	}
}
