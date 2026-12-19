package main

import (
	"context"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

const manualCookieName = "__Host-camera-signed-out"

func manualLoginCookie(age int) *http.Cookie {
	return &http.Cookie{Name: manualCookieName, Value: "1", Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: age}
}

type deviceContextKey struct{}

// Only requests sharing one real TLS connection can share this evidence.
type deviceConnection struct {
	mu    sync.Mutex
	peer  netip.AddrPort
	role  string
	until time.Time
}

func withDeviceConnection(ctx context.Context) context.Context {
	return context.WithValue(ctx, deviceContextKey{}, &deviceConnection{})
}

func (s *site) connectionRole(r *http.Request) string {
	if s.devices == nil {
		return ""
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Is4() || !peer.Addr().IsPrivate() || peer.Port() == 0 {
		return ""
	}
	cache, _ := r.Context().Value(deviceContextKey{}).(*deviceConnection)
	if cache != nil {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.peer == peer && s.now().Before(cache.until) {
			return cache.role
		}
	}
	// Android sees the Ethernet source address on wlan0. Podroid preserves
	// the original TCP endpoint but cannot see that hardware address itself.
	command := "PEER " + peer.Addr().String() + " " + strconv.Itoa(int(peer.Port()))
	reply, err := s.devices.request(r.Context(), command)
	if err != nil || reply.status != 200 {
		return ""
	}
	proof, ok := stringFields(reply.body, []string{"role"})
	if !ok || len(proof) != 1 {
		return ""
	}
	role := proof["role"]
	switch role {
	case "user":
		if len(s.viewers) == 0 {
			return ""
		}
	case "admin":
	case "none":
		role = ""
	default:
		return ""
	}
	if cache != nil {
		duration := 30 * time.Second
		if role == "" {
			duration = 5 * time.Second
		}
		cache.peer, cache.role, cache.until = peer, role, s.now().Add(duration)
	}
	return role
}

func (s *site) signInDevice(w http.ResponseWriter, r *http.Request) (session, bool) {
	if s.devices == nil || r.Method != "GET" {
		return session{}, false
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" && dest != "document" {
		return session{}, false
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.Header.Get("Sec-Fetch-User") != "?1" {
		return session{}, false
	}
	if s.trustedNetworkViewer(r) {
		user := session{trustedNetworkGuest: true}
		return user, s.issueSession(w, r, user)
	}
	role := s.connectionRole(r)
	if role == "" {
		return session{}, false
	}
	user := session{admin: role == "admin", deviceRole: role}
	return user, s.issueSession(w, r, user)
}
