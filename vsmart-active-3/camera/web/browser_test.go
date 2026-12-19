package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const homePeer = "192.168.50.100:49123"
const proxyPeer = "10.77.0.1:43921"

func browserFixture(t *testing.T, role string) (*site, *testBroker) {
	s, b := deviceSite(t, "")
	s.cfg.SplitHTTPS = true
	s.cfg.DNSName = cameraHost
	s.cfg.VPNAddress = "10.77.0.9"
	b.mu.Lock()
	b.reply = func(cmd string) string {
		switch cmd {
		case "PEER 192.168.50.100 49123":
			return brokerReply(200, fmt.Sprintf(`{"role":"%s"}`, role))
		case "PAIR 192.168.50.100 49123", "SLOT 1":
			return brokerReply(200, fmt.Sprintf(`{"slot":"1","role":"%s","address":"02:00:00:00:00:01"}`, role))
		}
		return brokerReply(200, `{"role":"none"}`)
	}
	b.mu.Unlock()
	return s, b
}

func browserCall(s *site, peer, path string, cookies []*http.Cookie, data map[string]string) *httptest.ResponseRecorder {
	host := cameraHost
	if peer == proxyPeer {
		host = s.cfg.VPNAddress
	}
	payload, _ := json.Marshal(data)
	method := "GET"
	if data != nil {
		method = "POST"
	}
	r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(string(payload)))
	r.RemoteAddr = peer
	if data != nil {
		r.Header.Set("X-Camera-Request", "1")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://"+host)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func newBrowserKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	der, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	return k, base64.StdEncoding.EncodeToString(der)
}
func signChallenge(t *testing.T, s *site, k *ecdsa.PrivateKey, key string) map[string]string {
	w := browserCall(s, proxyPeer, "/api/browser/challenge", nil, map[string]string{"key": key})
	var payload map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &payload) != nil {
		t.Fatalf("challenge %d", w.Code)
	}
	h := sha256.Sum256([]byte(payload["challenge"]))
	r, z, e := ecdsa.Sign(rand.Reader, k, h[:])
	if e != nil {
		t.Fatal(e)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	z.FillBytes(raw[32:])
	payload["signature"] = base64.StdEncoding.EncodeToString(raw)
	payload["key"] = key
	return payload
}
func TestTrustedBrowser(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			s, b := browserFixture(t, role)
			now := time.Now()
			s.now = func() time.Time { return now }
			k, key := newBrowserKey(t)
			wrong, other := newBrowserKey(t)
			pair := map[string]string{"key": key}
			const enroll = "/api/browser/pair"
			const challenge = "/api/browser/challenge"
			const resume = "/api/browser/resume"
			require := func(w *httptest.ResponseRecorder, want int) *httptest.ResponseRecorder {
				t.Helper()
				if w.Code != want {
					t.Fatalf("HTTP %d want %d: %.80s", w.Code, want, w.Body.String())
				}
				return w
			}
			require(browserCall(s, proxyPeer, challenge, nil, pair), 403)
			require(browserCall(s, homePeer, enroll, nil, pair), 403)
			local := require(browserCall(s, homePeer, "/", nil, nil), 200)
			if !strings.Contains(local.Body.String(), `content="pair"`) {
				t.Fatal("missing browser enrollment")
			}
			cookies := local.Result().Cookies()
			require(browserCall(s, proxyPeer, enroll, cookies, pair), 403)
			require(browserCall(s, "192.168.50.22:1234", enroll, cookies, pair), 403)
			require(browserCall(s, homePeer, enroll, cookies, pair), 204)
			data, e := os.ReadFile(s.browserFile())
			if e != nil || strings.Contains(string(data), "02:00:") || strings.Contains(string(data), testToken) {
				t.Fatal("unexpected private information")
			}
			require(browserCall(s, proxyPeer, challenge, nil, map[string]string{"key": other}), 403)
			require(browserCall(s, proxyPeer, resume, nil, signChallenge(t, s, wrong, key)), 403)
			stale := signChallenge(t, s, k, key)
			now = now.Add(61 * time.Second)
			require(browserCall(s, proxyPeer, resume, nil, stale), 403)
			signature := signChallenge(t, s, k, key)
			require(browserCall(s, homePeer, resume, nil, signature), 403)
			remote := require(browserCall(s, proxyPeer, resume, nil, signature), 204).Result().Cookies()
			require(browserCall(s, proxyPeer, resume, nil, signature), 403)
			page := require(browserCall(s, proxyPeer, "/", remote, nil), 200)
			if strings.Contains(page.Body.String(), `<html lang="en">`) != (role == "admin") {
				t.Fatal("role changed")
			}
			require(browserCall(s, "192.168.50.22:1234", "/api/settings", remote, nil), 401)
			require(browserCall(s, proxyPeer, enroll, remote, pair), 403)
			require(browserCall(s, proxyPeer, "/api/logout", remote, map[string]string{}), 200)
			require(browserCall(s, proxyPeer, challenge, nil, pair), 403)
			require(browserCall(s, homePeer, enroll, cookies, pair), 204)
			remote = require(browserCall(s, proxyPeer, resume, nil, signChallenge(t, s, k, key)), 204).Result().Cookies()
			require(browserCall(s, homePeer, enroll, cookies, map[string]string{"key": other}), 204)
			require(browserCall(s, proxyPeer, challenge, nil, pair), 403)
			require(browserCall(s, proxyPeer, "/api/settings", remote, nil), 401)
			remote = require(browserCall(s, proxyPeer, resume, nil, signChallenge(t, s, wrong, other)), 204).Result().Cookies()
			valid := signChallenge(t, s, wrong, other)
			b.mu.Lock()
			b.reply = func(string) string {
				return brokerReply(200, fmt.Sprintf(`{"slot":"1","role":"%s","address":"02:00:00:00:00:02"}`, role))
			}
			b.mu.Unlock()
			now = now.Add(31 * time.Second)
			require(browserCall(s, proxyPeer, resume, nil, valid), 403)
			require(browserCall(s, proxyPeer, "/api/settings", remote, nil), 401)
			now = now.Add(browserLifetime)
			require(browserCall(s, proxyPeer, challenge, nil, map[string]string{"key": other}), 403)
		})
	}
}
