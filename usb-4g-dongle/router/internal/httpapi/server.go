package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/terminal"
)

type Config struct {
	Username     string
	Credential   Credential
	Controller   control.Controller
	Now          func() time.Time
	Assets       fs.FS
	OpenTerminal func(context.Context, terminal.Size) (terminal.Session, error)
}
type session struct {
	csrf    string
	expires time.Time
}
type loginBucket struct {
	start time.Time
	count int
}
type Server struct {
	config    Config
	mux       *http.ServeMux
	mu        sync.Mutex
	sessions  map[string]session
	attempts  map[string]loginBucket
	hashSlots chan struct{}
}

const sessionCookie = "ufi_session"

func New(config Config) (*Server, error) {
	if config.Username == "" || !config.Credential.Valid() || config.Controller == nil {
		return nil, errors.New("invalid_server_configuration")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	s := &Server{config: config, mux: http.NewServeMux(), sessions: map[string]session{}, attempts: map[string]loginBucket{}, hashSlots: make(chan struct{}, 4)}
	s.mux.HandleFunc("POST /api/login", s.login)
	s.mux.Handle("GET /api/session", s.protect(false, http.HandlerFunc(s.session)))
	s.mux.Handle("POST /api/logout", s.protect(true, http.HandlerFunc(s.logout)))
	s.mux.Handle("GET /api/status", s.protect(false, http.HandlerFunc(s.status)))
	s.mux.Handle("GET /api/settings", s.protect(false, http.HandlerFunc(s.settings)))
	s.mux.Handle("GET /api/configuration", s.protect(false, http.HandlerFunc(s.settings)))
	s.mux.Handle("POST /api/settings", s.protect(true, http.HandlerFunc(s.changeSettings)))
	s.mux.Handle("POST /api/configuration", s.protect(true, http.HandlerFunc(s.changeSettings)))
	s.mux.Handle("POST /api/action", s.protect(true, http.HandlerFunc(s.action)))
	s.mux.Handle("GET /api/logs", s.protect(false, http.HandlerFunc(s.logs)))
	s.mux.Handle("GET /api/terminal", s.protect(false, http.HandlerFunc(s.terminal)))
	if config.Assets != nil {
		s.mux.Handle("GET /", http.FileServer(http.FS(config.Assets)))
	}
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'self'")
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/") && r.TLS == nil {
		failure(w, 400, "https_required")
		return
	}
	s.mux.ServeHTTP(w, r)
}

func respond(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		status = 500
		data = []byte(`{"error":"response_unavailable"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(data, '\n'))
}
func failure(w http.ResponseWriter, status int, code string) {
	respond(w, status, map[string]string{"error": code})
}
func sameOrigin(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Site") != "cross-site" && (r.Header.Get("Origin") == "" || r.Header.Get("Origin") == "https://"+r.Host)
}

func decode(r *http.Request, maximum int, target any) error {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		return errors.New("json_required")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, int64(maximum+1)))
	if err != nil || len(data) > maximum || !utf8.Valid(data) {
		return errors.New("invalid_document")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(target); err != nil {
		return errors.New("invalid_document")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid_document")
	}
	return nil
}

func (s *Server) loggedIn(r *http.Request) (session, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.sessions[cookie.Value]
	if ok && !s.config.Now().Before(v.expires) {
		delete(s.sessions, cookie.Value)
		return session{}, false
	}
	return v, ok
}

func (s *Server) protect(change bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value, ok := s.loggedIn(r)
		if !ok {
			failure(w, 401, "authentication_required")
			return
		}
		if change && (!sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(value.csrf)) != 1) {
			failure(w, 403, "request_verification_failed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) allowLogin(r *http.Request) bool {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	now := s.config.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, b := range s.attempts {
		if now.Sub(b.start) >= time.Minute {
			delete(s.attempts, key)
		}
	}
	if len(s.attempts) >= 128 {
		if _, exists := s.attempts[ip]; !exists {
			return false
		}
	}
	b := s.attempts[ip]
	if b.start.IsZero() || now.Sub(b.start) >= time.Minute {
		b = loginBucket{start: now}
	}
	b.count++
	s.attempts[ip] = b
	return b.count <= 5
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		failure(w, 403, "request_verification_failed")
		return
	}
	if !s.allowLogin(r) {
		w.Header().Set("Retry-After", "60")
		failure(w, 429, "login_rate_limited")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if decode(r, 2048, &input) != nil {
		failure(w, 400, "invalid_login_document")
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		failure(w, 429, "login_rate_limited")
		return
	}
	valid := s.config.Credential.Verify(input.Password)
	if subtle.ConstantTimeCompare([]byte(input.Username), []byte(s.config.Username)) != 1 || !valid {
		failure(w, 401, "invalid_login")
		return
	}
	id, err := token()
	if err != nil {
		failure(w, 500, "authentication_unavailable")
		return
	}
	csrf, err := token()
	if err != nil {
		failure(w, 500, "authentication_unavailable")
		return
	}
	s.mu.Lock()
	now := s.config.Now()
	for key, value := range s.sessions {
		if !now.Before(value.expires) {
			delete(s.sessions, key)
		}
	}
	if len(s.sessions) >= 32 {
		var oldest string
		var expiry time.Time
		for key, value := range s.sessions {
			if oldest == "" || value.expires.Before(expiry) {
				oldest = key
				expiry = value.expires
			}
		}
		delete(s.sessions, oldest)
	}
	s.sessions[id] = session{csrf: csrf, expires: now.Add(30 * time.Minute)}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 1800})
	respond(w, 200, map[string]string{"username": s.config.Username, "csrf_token": csrf})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	value, _ := s.loggedIn(r)
	respond(w, 200, map[string]string{"username": s.config.Username, "csrf_token": value.csrf})
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	cookie, _ := r.Cookie(sessionCookie)
	s.mu.Lock()
	delete(s.sessions, cookie.Value)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	respond(w, 200, map[string]bool{"logged_out": true})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	status, err := s.config.Controller.Status(r.Context())
	if err != nil {
		failure(w, 503, "control_unavailable")
		return
	}
	respond(w, 200, status)
}
func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.config.Controller.Settings(r.Context())
	if err != nil {
		failure(w, 503, "control_unavailable")
		return
	}
	if r.URL.Path == "/api/configuration" {
		w.Header().Set("Content-Disposition", `attachment; filename="ufi-router-config.json"`)
	}
	respond(w, 200, settings.Public())
}
func (s *Server) changeSettings(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		failure(w, 400, "json_required")
		return
	}
	c, err := control.DecodeConfig(r.Body)
	if err != nil {
		failure(w, 400, "invalid_configuration")
		return
	}
	s.submit(w, r, control.Action{Kind: "settings", Config: &c})
}
func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	var action control.Action
	if decode(r, 2048, &action) != nil || action.Config != nil {
		failure(w, 400, "invalid_action")
		return
	}
	if control.ValidateAction(action) != nil {
		if action.Kind == "confirm" || action.Kind == "rollback" {
			failure(w, 400, "invalid_transaction_id")
		} else {
			failure(w, 400, "invalid_action")
		}
		return
	}
	s.submit(w, r, action)
}
func (s *Server) submit(w http.ResponseWriter, r *http.Request, action control.Action) {
	op, err := s.config.Controller.Submit(r.Context(), action)
	if err != nil {
		if errors.Is(err, control.ErrBusy) {
			failure(w, 409, "control_busy")
		} else if errors.Is(err, control.ErrCheckChanged) {
			failure(w, 409, "connection_check_changed")
		} else if errors.Is(err, control.ErrTelnyxUnavailable) {
			failure(w, 503, "telnyx_unavailable")
		} else if errors.Is(err, control.ErrRecoveryRequired) {
			failure(w, 409, "settings_recovery_required")
		} else {
			failure(w, 503, "control_unavailable")
		}
		return
	}
	respond(w, 202, op)
}
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	value, err := s.config.Controller.Logs(r.Context())
	if err != nil {
		failure(w, 503, "logs_unavailable")
		return
	}
	respond(w, 200, value)
}
