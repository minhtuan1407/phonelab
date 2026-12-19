package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const browserLifetime = 30 * 24 * time.Hour

// Only public keys and opaque enrollment identifiers persist. The MAC and
// the bridge token never enter the browser or the saved browser registry.
type browserEntry struct {
	PublicKey  string
	Enrollment string
	Expires    time.Time
}
type browserRegistry struct {
	sync.Mutex
	pending map[string]browserChallenge
}
type browserChallenge struct {
	key   string
	until time.Time
}
type browserList [3]browserEntry

func (s *site) browserFile() string {
	return filepath.Join(filepath.Dir(s.cfg.SettingsFile), "paired-browsers.json")
}

func (s *site) homeCamera(r *http.Request) bool {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return s.cfg.SplitHTTPS && s.devices != nil && err == nil && netip.MustParsePrefix("192.168.50.0/24").Contains(peer.Addr()) && s.cfg.publicHost(r.Host, "443") == cameraHost
}

// Caddy uses the numeric upstream Host and rewrites the exact camera Origin.
// Never decide this from X-Forwarded-For or other client-supplied evidence.
func (s *site) publicCamera(r *http.Request) bool {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return s.cfg.SplitHTTPS && s.devices != nil && err == nil && peer.Addr() == netip.MustParseAddr("10.77.0.1") && s.cfg.VPNAddress == "10.77.0.9" && s.cfg.publicHost(r.Host, "443") == s.cfg.VPNAddress
}

func (s *site) enrollment(r *http.Request, command string) (int, string, string) {
	reply, err := s.devices.request(r.Context(), command)
	if err != nil || reply.status != 200 {
		return -1, "", ""
	}
	f, ok := stringFields(reply.body, []string{"slot", "role", "address"})
	slot, e := strconv.Atoi(f["slot"])
	addr, aerr := net.ParseMAC(f["address"])
	role := f["role"]
	if !ok || e != nil || slot < 1 || slot > 3 || aerr != nil || len(addr) != 6 || (role != "admin" && (role != "user" || len(s.viewers) == 0)) {
		return -1, "", ""
	}
	mac := hmac.New(sha256.New, []byte(s.devices.token))
	mac.Write([]byte("camera enrollment " + f["slot"] + " " + role + " " + addr.String()))
	return slot - 1, role, hex.EncodeToString(mac.Sum(nil))
}

func (s *site) browserList() (browserList, bool) {
	var list browserList
	data, err := boundedFile(s.browserFile(), 4096)
	if err != nil {
		return list, errors.Is(err, os.ErrNotExist)
	}
	err = json.Unmarshal(data, &list)
	return list, err == nil
}

func (s *site) findBrowser(key string) (int, browserEntry) {
	list, ok := s.browserList()
	if ok && key != "" {
		for i, v := range list {
			if v.PublicKey == key && s.now().Before(v.Expires) {
				return i, v
			}
		}
	}
	return -1, browserEntry{}
}

func parseBrowserKey(encoded string) *ecdsa.PublicKey {
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) != 91 || base64.StdEncoding.EncodeToString(data) != encoded {
		return nil
	}
	v, err := x509.ParsePKIXPublicKey(data)
	pub, ok := v.(*ecdsa.PublicKey)
	if err != nil || !ok || pub.Curve != elliptic.P256() {
		return nil
	}
	return pub
}

func (s *site) pairBrowser(r *http.Request, key string) bool {
	if !s.homeCamera(r) {
		return false
	}
	user, valid := s.currentSession(r)
	if !valid || user.deviceRole == "" {
		return false
	}
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	i, role, tag := s.enrollment(r, "PAIR "+peer.Addr().String()+" "+strconv.Itoa(int(peer.Port())))
	if i < 0 || role != user.deviceRole {
		return false
	}
	cookie, _ := sessionKey(r)
	s.browsers.Lock()
	defer s.browsers.Unlock()
	s.authMu.Lock()
	defer s.authMu.Unlock()
	current, found := s.sessions[cookie]
	if !found || current.deviceRole != role || !s.now().Before(current.expires) {
		return false
	}
	list, ok := s.browserList()
	if !ok {
		return false
	}
	for j, v := range list {
		if j != i && v.PublicKey == key {
			return false
		}
	}
	old := list[i]
	if old.PublicKey != key || old.Enrollment != tag || old.Expires.Before(s.now().Add(browserLifetime-24*time.Hour)) {
		list[i] = browserEntry{key, tag, s.now().Add(browserLifetime)}
		if saveJSON(s.browserFile(), list) != nil {
			return false
		}
		s.dropRemoteSessions(old.PublicKey)
	}
	current.pairedKey = key
	s.sessions[cookie] = current
	return true
}

// Caller holds both browsers and authMu.
func (s *site) dropRemoteSessions(key string) {
	for nonce, c := range s.browsers.pending {
		if c.key == key {
			delete(s.browsers.pending, nonce)
		}
	}
	for k, v := range s.sessions {
		if v.remoteBrowser && v.pairedKey == key {
			delete(s.sessions, k)
		}
	}
}

func (s *site) forgetBrowser(key string) bool {
	s.browsers.Lock()
	defer s.browsers.Unlock()
	list, ok := s.browserList()
	if ok {
		for i, v := range list {
			if v.PublicKey == key {
				list[i] = browserEntry{}
				ok = saveJSON(s.browserFile(), list) == nil
			}
		}
	}
	s.authMu.Lock()
	s.dropRemoteSessions(key)
	s.authMu.Unlock()
	return ok
}

// Recheck the current phone policy, including both role and device identity.
func (s *site) checkBrowser(r *http.Request, key string) (session, bool) {
	i, v := s.findBrowser(key)
	if i < 0 {
		return session{}, false
	}
	slot, role, tag := s.enrollment(r, "SLOT "+strconv.Itoa(i+1))
	if slot != i || tag != v.Enrollment {
		return session{}, false
	}
	return session{admin: role == "admin", remoteBrowser: true, pairedKey: key, checkedUntil: minTime(s.now().Add(30*time.Second), v.Expires)}, true
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (s *site) validBrowserSession(r *http.Request, cookie [32]byte, user session) bool {
	if !s.publicCamera(r) {
		return false
	}
	if s.now().Before(user.checkedUntil) {
		return true
	}
	s.browsers.Lock()
	defer s.browsers.Unlock()
	checked, ok := s.checkBrowser(r, user.pairedKey)
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if _, found := s.sessions[cookie]; !found || !ok || checked.admin != user.admin {
		delete(s.sessions, cookie)
		return false
	}
	user.checkedUntil = checked.checkedUntil
	s.sessions[cookie] = user
	return true
}

func (s *site) browserRequest(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") {
		return
	}
	deny := func() { writeError(w, 403, "Sign in to continue.") }
	if len(r.Header.Values("Origin")) != 1 {
		deny()
		return
	}
	f, ok := input(w, r, "key", "challenge", "signature")
	if !ok {
		return
	}
	key := f["key"]
	pub := parseBrowserKey(key)
	if pub == nil {
		deny()
		return
	}
	if r.URL.Path == "/api/browser/pair" {
		if len(f) != 1 || !s.pairBrowser(r, key) {
			deny()
			return
		}
		w.WriteHeader(204)
		return
	}
	if _, err := r.Cookie(manualCookieName); err != http.ErrNoCookie || !s.publicCamera(r) {
		deny()
		return
	}
	b := &s.browsers
	b.Lock()
	defer b.Unlock()
	if r.URL.Path == "/api/browser/challenge" {
		if i, _ := s.findBrowser(key); len(f) != 1 || i < 0 {
			deny()
			return
		}
		if b.pending == nil {
			b.pending = make(map[string]browserChallenge)
		}
		for k, c := range b.pending {
			if !s.now().Before(c.until) {
				delete(b.pending, k)
			}
		}
		if len(b.pending) >= 32 {
			deny()
			return
		}
		var nonce [32]byte
		rand.Read(nonce[:])
		challenge := "camera-v1:" + cameraHost + ":" + base64.RawURLEncoding.EncodeToString(nonce[:])
		b.pending[challenge] = browserChallenge{key, s.now().Add(time.Minute)}
		writeJSON(w, 200, map[string]string{"challenge": challenge})
		return
	}
	challenge := f["challenge"]
	c, found := b.pending[challenge]
	delete(b.pending, challenge)
	sig, err := base64.StdEncoding.Strict().DecodeString(f["signature"])
	digest := sha256.Sum256([]byte(challenge))
	if !found || c.key != key || !s.now().Before(c.until) || err != nil || len(sig) != 64 ||
		!ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		deny()
		return
	}
	user, valid := s.checkBrowser(r, key)
	if !valid {
		deny()
		return
	}
	if !s.issueSession(w, r, user) {
		deny()
		return
	}
	w.WriteHeader(204)
}
