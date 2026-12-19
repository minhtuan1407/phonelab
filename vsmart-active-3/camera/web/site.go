package main

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed static/*
var pages embed.FS

type site struct {
	cfg            config
	admin          *account
	viewers        []*account
	bridge         cameraBridge
	devices        *cameraBridge
	now            func() time.Time
	authMu         sync.Mutex
	browsers       browserRegistry
	trustedNetwork trustedNetworkAccess
	sessions       map[[32]byte]session
	attempts       map[string]loginWindow
	loginWorkers   chan struct{}
	audioReaders   chan struct{}
	settingsMu     sync.Mutex
	desired        settings
}

func headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "microphone=(self), camera=()")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; worker-src 'self'; media-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
}

// Android forwards the public HTTP and HTTPS ports to the guest's high ports.
func (cfg *config) publicHost(authority, publicPort string) string {
	host := strings.TrimSuffix(authority, ":"+publicPort)
	if host == cfg.Address || host == cfg.VPNAddress {
		return host
	}
	// An ASCII DNS name can change case without changing its byte length.
	if cfg.DNSName != "" && len(host) == len(cfg.DNSName) && strings.EqualFold(host, cfg.DNSName) {
		return cfg.DNSName
	}
	return ""
}

func (s *site) redirectHTTP(w http.ResponseWriter, r *http.Request) {
	headers(w)
	host := cmp.Or(s.cfg.publicHost(r.Host, "80"), s.cfg.DNSName, s.cfg.Address)
	if s.cfg.SplitHTTPS && strings.EqualFold(strings.TrimSuffix(r.Host, ":80"), immichHost) {
		host = immichHost
	}
	w.Header().Set("Location", "https://"+host+"/")
	// 303 makes a browser discard a plaintext POST body before following the redirect.
	w.WriteHeader(http.StatusSeeOther)
}

func writeJSON(w http.ResponseWriter, status int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(obj)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func method(w http.ResponseWriter, r *http.Request, expected string) bool {
	if r.Method == expected {
		return true
	}
	w.Header().Set("Allow", expected)
	writeError(w, 405, "Method unavailable.")
	return false
}

func requestProof(w http.ResponseWriter, r *http.Request) bool {
	if proof := r.Header.Values("X-Camera-Request"); len(proof) != 1 || proof[0] != "1" {
		writeError(w, 403, "Request header missing or invalid.")
		return false
	}
	return true
}

// Settings and login endpoints take one flat JSON object with known string fields.
func input(w http.ResponseWriter, r *http.Request, keys ...string) (map[string]string, bool) {
	if !requestProof(w, r) {
		return nil, false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, 415, "Expected JSON.")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, 413, "Request too large.")
		} else {
			writeError(w, 400, "Cannot read request.")
		}
		return nil, false
	}
	fields, valid := stringFields(body, keys)
	if !valid {
		writeError(w, 400, "Invalid JSON fields.")
	}
	return fields, valid
}

func stringFields(data []byte, keys []string) (map[string]string, bool) {
	d := json.NewDecoder(bytes.NewReader(data))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]string, len(keys))
	for d.More() {
		name, err := d.Token()
		key, ok := name.(string)
		if err != nil || !ok || !slices.Contains(keys, key) {
			return nil, false
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, false
		}
		value, err := d.Token()
		str, ok := value.(string)
		if err != nil || !ok {
			return nil, false
		}
		fields[key] = str
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err = d.Token()
	return fields, err == io.EOF
}

func static(w http.ResponseWriter, r *http.Request, name, mediaType, language string, browserMode ...string) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, 405, "Method unavailable.")
		return
	}
	data, err := pages.ReadFile("static/" + name)
	if err != nil {
		writeError(w, 500, "Page unavailable.")
		return
	}
	if len(browserMode) > 0 && browserMode[0] != "" {
		data = bytes.Replace(data, []byte("<head>"), []byte(`<head><meta name="camera-browser" content="`+browserMode[0]+`"><script defer src="/static/browser.js"></script>`), 1)
	}
	if language != "" {
		w.Header().Set("Content-Language", language)
		if name == "index.html" && language == "vi" {
			data = bytes.Replace(data, []byte(`<html lang="en">`), []byte(`<html lang="vi">`), 1)
		}
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != "HEAD" {
		w.Write(data)
	}
}

func validLens(id string) bool {
	return id == "0" || id == "2" || id == "3"
}

func frameCommand(query string) (string, bool) {
	if query == "" {
		return "FRAME", true
	}
	if strings.Count(query, "&") != 1 {
		return "", false
	}
	fields, err := url.ParseQuery(query)
	if err != nil || len(fields["lens"]) != 1 || len(fields["generation"]) != 1 {
		return "", false
	}
	id := fields.Get("lens")
	// A generation must also be an exact integer in the browser.
	generation, err := strconv.ParseUint(fields.Get("generation"), 10, 53)
	if !validLens(id) || err != nil {
		return "", false
	}
	return "FRAME " + id + " " + strconv.FormatUint(generation, 10), true
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers(w)
	host := s.cfg.publicHost(r.Host, "443")
	if r.TLS == nil || host == "" {
		writeError(w, 403, "Address not accepted.")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		authority, secure := strings.CutPrefix(origins[0], "https://")
		if len(origins) != 1 || !secure || s.cfg.publicHost(authority, "443") != host {
			writeError(w, 403, "Request origin not accepted.")
			return
		}
	}
	path := r.URL.Path
	if path == "/playback" || path == "/api/history" || strings.HasPrefix(path, "/api/history/") {
		s.history(w, r)
		return
	}
	var user session
	switch path {
	case "/history-login":
		static(w, r, "login.html", "text/html; charset=utf-8", "vi")
		return
	case "/api/trusted-network-check":
		s.trustedNetworkCheck(w, r)
		return
	case "/login":
		if _, err := r.Cookie(manualCookieName); err == http.ErrNoCookie && s.devices != nil && r.Method == "GET" {
			_, valid := s.currentSession(r)
			if !valid {
				_, valid = s.signInDevice(w, r)
			}
			if valid {
				w.Header().Set("Location", "/")
				w.WriteHeader(http.StatusSeeOther)
				return
			}
		}
		mode := ""
		if _, err := r.Cookie(manualCookieName); err == http.ErrNoCookie && s.publicCamera(r) {
			mode = "resume"
		}
		static(w, r, "login.html", "text/html; charset=utf-8", "vi", mode)
		return
	case "/api/browser/pair", "/api/browser/challenge", "/api/browser/resume":
		s.browserRequest(w, r)
		return
	case "/static/playback.js", "/static/browser.js", "/static/app.js", "/static/i18n.js", "/static/intercom.js", "/static/pcm-capture.js", "/static/fast-video.js":
		static(w, r, strings.TrimPrefix(path, "/static/"), "text/javascript; charset=utf-8", "")
		return
	case "/static/style.css":
		static(w, r, "style.css", "text/css; charset=utf-8", "")
		return
	case "/api/login":
		if !method(w, r, "POST") {
			return
		}
		if fields, ok := input(w, r, "username", "password", "remember"); ok {
			s.login(w, r, fields)
		}
		return
	case "/api/logout":
		// An explicit sign-out must also work when the automatic session just
		// expired or Android can no longer verify the device.
		if s.devices == nil {
			if _, ok := s.currentSession(r); !ok {
				writeError(w, 401, "Sign in to continue.")
				return
			}
		}
		if method(w, r, "POST") {
			if _, ok := input(w, r); ok {
				s.logout(w, r)
			}
		}
		return
	case "/", "/api/status", "/api/frame", "/api/video", "/api/lens", "/api/light", "/api/settings", "/api/zoom",
		"/api/audio/listen", "/api/audio/talk/start", "/api/audio/talk/data", "/api/audio/talk/stop":
		var ok bool
		user, ok = s.currentSession(r)
		if !ok && path == "/" {
			user, ok = s.signInDevice(w, r)
		}
		if !ok {
			if path == "/" {
				w.Header().Set("Location", "/login")
				w.WriteHeader(303)
			} else {
				writeError(w, 401, "Sign in to continue.")
			}
			return
		}
	default:
		writeError(w, 404, "Page unavailable.")
		return
	}
	switch path {
	case "/":
		language := "vi"
		if user.admin {
			language = "en"
		}
		mode := ""
		if user.deviceRole != "" && s.homeCamera(r) {
			mode = "pair"
		} else if user.trustedNetworkGuest {
			mode = "resume"
		}
		static(w, r, "index.html", "text/html; charset=utf-8", language, mode)
	case "/api/status":
		if method(w, r, "GET") {
			s.relay(w, r, "STATUS")
		}
	case "/api/frame":
		if !method(w, r, "GET") {
			return
		}
		command, ok := frameCommand(r.URL.RawQuery)
		if !ok {
			writeError(w, 400, "Invalid frame lens or generation.")
			return
		}
		s.relay(w, r, command)
	case "/api/video":
		if !method(w, r, "GET") {
			return
		}
		command, ok := videoCommand(r.URL.RawQuery)
		if !ok {
			writeError(w, 400, "Invalid video generation or sequence.")
			return
		}
		s.liveVideo(w, r, command)
	case "/api/lens":
		if !method(w, r, "POST") {
			return
		}
		fields, ok := input(w, r, "id")
		if !ok {
			return
		}
		id := fields["id"]
		if !validLens(id) {
			writeError(w, 400, "Unknown lens.")
			return
		}
		s.relay(w, r, "SELECT "+id)
	case "/api/light":
		if !method(w, r, "POST") {
			return
		}
		fields, ok := input(w, r, "state")
		if !ok {
			return
		}
		state := fields["state"]
		if r.URL.RawQuery != "" || (state != "on" && state != "off") {
			writeError(w, 400, "Choose light on or off.")
			return
		}
		s.relay(w, r, "LIGHT "+state)
	case "/api/settings":
		s.settings(w, r, user.admin)
	case "/api/audio/listen", "/api/audio/talk/start", "/api/audio/talk/data", "/api/audio/talk/stop":
		s.audio(w, r)
	case "/api/zoom":
		if method(w, r, "POST") {
			s.updateSettings(w, r, user.admin, "zoom")
		}
	}
}

func (s *site) relay(w http.ResponseWriter, r *http.Request, command string) {
	s.relayBody(w, r, command, nil)
}

func (s *site) relayBody(w http.ResponseWriter, r *http.Request, command string, body []byte) {
	reply, err := s.bridge.exchange(r.Context(), command, body)
	writeCameraReply(w, reply, err)
}

func writeCameraReply(w http.ResponseWriter, reply cameraReply, err error) {
	if err != nil {
		if errors.Is(err, errBridgeReply) {
			writeError(w, 502, "Invalid camera response.")
		} else {
			writeError(w, 503, "Camera unavailable.")
		}
		return
	}
	w.Header().Set("Content-Type", reply.mediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(reply.body)))
	w.WriteHeader(reply.status)
	w.Write(reply.body)
}
