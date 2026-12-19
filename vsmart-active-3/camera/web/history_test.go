package main

import (
	"net/http"
	"testing"
)

func TestHistoryPermissions(t *testing.T) {
	s, _, _ := testSite(t)
	for _, url := range []string{"/api/history", "/api/history/1797223253088-60187-a.mp4"} {
		for _, method := range []string{"GET", "HEAD"} {
			if request(s, method, url, "", nil, nil).Code != 401 {
				t.Fatal("unprotected history")
			}
		}
	}
	if w := request(s, "GET", "/playback", "", nil, nil); w.Code != 303 || w.Header().Get("Location") != "/history-login" {
		t.Fatal("missing history login")
	}
	cookie := signIn(t, s)
	if w := request(s, "GET", "/playback", "", cookie, nil); w.Code != 200 || w.Header().Get("Content-Language") != "en" {
		t.Fatal("admin playback")
	}
	for _, url := range []string{"/api/history/../private", "/api/history/bad.mp4", "/api/history/1797223253088-60187-a.mp4.part"} {
		if request(s, "GET", url, "", cookie, nil).Code != 404 {
			t.Fatal("accepted invalid clip")
		}
	}
	if request(s, "GET", "/api/history/1797223253088-60187-a.mp4", "", cookie, map[string]string{"Range": "bytes=0-20,25-35"}).Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatal("multi-range allowed")
	}
}
