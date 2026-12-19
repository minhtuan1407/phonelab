package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	cookieName  = "__Host-vsmart-session"
	sessionTTL  = 30 * time.Minute
	loginPeriod = time.Minute
)

type loginWindow struct {
	used int
	end  time.Time
}

type session struct {
	expires    time.Time
	admin      bool
	remembered *account
	// Password sessions travel normally. A device session needs continuing
	// proof of its role on the connection carrying the cookie.
	deviceRole          string
	pairedKey           string
	remoteBrowser       bool
	trustedNetworkGuest bool
	checkedUntil        time.Time
}

func sessionKey(r *http.Request) ([32]byte, bool) {
	cookie, err := r.Cookie(cookieName)
	if err != nil || len(cookie.Value) != 43 {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(cookie.Value)), true
}

func (s *site) currentSession(r *http.Request) (session, bool) {
	key, ok := sessionKey(r)
	if !ok {
		return session{}, false
	}
	s.authMu.Lock()
	user, found := s.sessions[key]
	if !found || !s.now().Before(user.expires) {
		delete(s.sessions, key)
		s.authMu.Unlock()
		return session{}, false
	}
	s.authMu.Unlock()
	if user.trustedNetworkGuest && !s.trustedNetworkViewer(r) {
		return session{}, false
	}
	if user.deviceRole != "" && s.connectionRole(r) != user.deviceRole {
		return session{}, false
	}
	if user.remoteBrowser && !s.validBrowserSession(r, key, user) {
		return session{}, false
	}
	return user, true
}

func sessionCookie(value string, age int) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: age,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
}

func (s *site) logout(w http.ResponseWriter, r *http.Request) {
	key, _ := sessionKey(r)
	s.authMu.Lock()
	user := s.sessions[key]
	delete(s.sessions, key)
	if user.remembered != nil && s.saveLoginsLocked() != nil {
		s.sessions[key] = user
		s.authMu.Unlock()
		writeError(w, 500, "Could not revoke saved login.")
		return
	}
	s.authMu.Unlock()
	forgotten := user.pairedKey == "" || s.forgetBrowser(user.pairedKey)
	http.SetCookie(w, sessionCookie("", -1))
	if s.devices != nil {
		http.SetCookie(w, manualLoginCookie(0))
	}
	if !forgotten {
		writeError(w, 500, "Browser removal failed.")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *site) reserveLogin(host string) (time.Time, int) {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	now := s.now()
	for ip, window := range s.attempts {
		if !now.Before(window.end) {
			delete(s.attempts, ip)
		}
	}
	window, found := s.attempts[host]
	if !found {
		if len(s.attempts) >= 256 {
			return time.Time{}, int(loginPeriod.Seconds())
		}
		window.end = now.Add(loginPeriod)
	}
	if window.used >= 5 {
		return time.Time{}, max(1, int(window.end.Sub(now).Seconds())+1)
	}
	window.used++
	s.attempts[host] = window
	return window.end, 0
}

func (s *site) login(w http.ResponseWriter, r *http.Request, fields map[string]string) {
	remember, set := fields["remember"]
	if _, ok := fields["username"]; !ok || (set && remember != "1") || len(fields["password"]) == 0 {
		writeError(w, 400, "Expected username and password.")
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = "unknown"
	}
	select {
	case s.loginWorkers <- struct{}{}:
		defer func() { <-s.loginWorkers }()
	default:
		w.Header().Set("Retry-After", "2")
		writeError(w, 429, "Please try again shortly.")
		return
	}
	reservedUntil, retry := s.reserveLogin(host)
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeError(w, 429, "Too many sign-in attempts. Try again shortly.")
		return
	}
	// Unknown users still undergo one password derivation at the same cost.
	username := []byte(fields["username"])
	chosen := s.admin
	for _, viewer := range s.viewers {
		if subtle.ConstantTimeCompare(username, []byte(viewer.username)) == 1 {
			chosen = viewer
		}
	}
	derived, err := pbkdf2.Key(sha256.New, fields["password"], chosen.salt, s.cfg.Iterations, 32)
	if err != nil {
		writeError(w, 500, "Sign-in unavailable.")
		return
	}
	valid := subtle.ConstantTimeCompare(derived, chosen.hash) &
		subtle.ConstantTimeCompare(username, []byte(chosen.username))
	if valid != 1 {
		writeError(w, 401, "Incorrect username or password.")
		return
	}
	s.authMu.Lock()
	// Refund this attempt alone. A viewer's valid login cannot clear earlier admin failures.
	if window, ok := s.attempts[host]; ok && window.end.Equal(reservedUntil) {
		window.used--
		if window.used == 0 {
			delete(s.attempts, host)
		} else {
			s.attempts[host] = window
		}
	}
	s.authMu.Unlock()
	user := session{admin: chosen == s.admin}
	if set {
		user.remembered = chosen
	}
	if !s.issueSession(w, r, user) {
		writeError(w, 500, "Could not save login.")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *site) issueSession(w http.ResponseWriter, r *http.Request, user session) bool {
	var random [32]byte
	rand.Read(random[:])
	token := base64.RawURLEncoding.EncodeToString(random[:])
	key := sha256.Sum256([]byte(token))
	now := s.now()
	s.authMu.Lock()
	old, _ := sessionKey(r)
	previous, existed := s.sessions[old]
	delete(s.sessions, old)
	// Bound password sessions independently so public guest traffic cannot
	// evict a saved login. On replacement, retire the prior token on disk.
	persistent := user.remembered != nil
	limit, ttl := 64, sessionTTL
	if persistent {
		limit, ttl = maxRemembered, rememberedTTL
	}
	var oldest [32]byte
	var earliest time.Time
	count := 0
	for existing, v := range s.sessions {
		if !now.Before(v.expires) {
			delete(s.sessions, existing)
			continue
		}
		if (v.remembered != nil) != persistent {
			continue
		}
		count++
		if earliest.IsZero() || v.expires.Before(earliest) {
			oldest, earliest = existing, v.expires
		}
	}
	evicted := s.sessions[oldest]
	if count >= limit {
		delete(s.sessions, oldest)
	}
	user.expires = now.Add(ttl)
	s.sessions[key] = user
	if (persistent || previous.remembered != nil) && s.saveLoginsLocked() != nil {
		delete(s.sessions, key)
		if existed {
			s.sessions[old] = previous
		}
		if count >= limit {
			s.sessions[oldest] = evicted
		}
		s.authMu.Unlock()
		return false
	}
	s.authMu.Unlock()
	http.SetCookie(w, sessionCookie(token, int(ttl.Seconds())))
	if _, err := r.Cookie(manualCookieName); err == nil {
		http.SetCookie(w, manualLoginCookie(-1))
	}
	return true
}
