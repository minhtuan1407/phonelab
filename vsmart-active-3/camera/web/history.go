package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"time"
)

var historyPath = regexp.MustCompile(`^/api/history(/[0-9]{13}-[0-9]{4,6}-[av]\.mp4)?$`)
var historyRange = regexp.MustCompile(`^bytes=([0-9]{1,14}-[0-9]{0,14}|-[0-9]{1,14})$`)
var historyClient = &http.Client{
	Transport:     &http.Transport{ResponseHeaderTimeout: 6 * time.Second, IdleConnTimeout: 30 * time.Second, MaxConnsPerHost: 8},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       2 * time.Minute,
}

func (s *site) history(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, 405, "Method unavailable.")
		return
	}
	page := r.URL.Path == "/playback"
	u, ok := s.currentSession(r)
	if page && !ok && r.Method == "GET" {
		u, ok = s.signInDevice(w, r)
	}
	// Network membership alone grants live viewing only. Check every seek.
	if !ok || u.trustedNetworkGuest {
		if page {
			http.Redirect(w, r, "/history-login", http.StatusSeeOther)
			return
		}
		status := 401
		if ok {
			status = 403
		}
		writeError(w, status, "Sign in to view recordings.")
		return
	}
	if page {
		lang := "vi"
		if u.admin {
			lang = "en"
		}
		static(w, r, "index.html", "text/html; charset=utf-8", lang)
		return
	}
	if !historyPath.MatchString(r.URL.Path) {
		writeError(w, 404, "Recording unavailable.")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://127.0.0.1:18769"+r.URL.Path, nil)
	if err != nil || len(s.bridge.token) != 64 {
		writeError(w, 503, "Recorder unavailable.")
		return
	}
	if ranges := r.Header.Values("Range"); len(ranges) > 0 {
		if len(ranges) != 1 || !historyRange.MatchString(ranges[0]) {
			writeError(w, 416, "Range unavailable.")
			return
		}
		req.Header.Set("Range", ranges[0])
	}
	key := hmac.New(sha256.New, []byte(s.bridge.token))
	key.Write([]byte("camera history v1"))
	req.Header.Set("X-History-Key", hex.EncodeToString(key.Sum(nil)))
	res, err := historyClient.Do(req)
	if err != nil {
		writeError(w, 503, "Recorder unavailable.")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 206 && res.StatusCode != 416 && res.StatusCode != 404 {
		writeError(w, 503, "Recorder unavailable.")
		return
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Accept-Ranges", "Content-Range"} {
		if value := res.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	w.WriteHeader(res.StatusCode)
	if r.Method == "GET" {
		io.Copy(w, res.Body)
	}
}
