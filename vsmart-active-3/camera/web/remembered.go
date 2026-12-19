package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strconv"
	"time"
)

const rememberedTTL = 365 * 24 * time.Hour
const maxRemembered = 32

// Only password logins may opt in. The unguessable credential remains in
// the browser's Secure, HttpOnly cookie. The file cannot be used as a cookie.
type rememberedLogin struct {
	Digest  string `json:"digest"`
	Until   int64  `json:"until"`
	Binding string `json:"binding"`
}

func (s *site) rememberedPath() string {
	return filepath.Join(filepath.Dir(s.cfg.SettingsFile), "remembered-logins.json")
}

// Bind each record to the original account, password verifier, privilege,
// session digest and fixed deadline. Never restore the role from disk.
func (s *site) binding(rec rememberedLogin, a *account) []byte {
	h := hmac.New(sha256.New, []byte(s.bridge.token))
	h.Write([]byte("camera password session v1\x00" + rec.Digest + "\x00" + strconv.FormatInt(rec.Until, 10) + "\x00" + strconv.FormatBool(a == s.admin) + "\x00" + a.username + "\x00"))
	h.Write(a.hash)
	return h.Sum(nil)
}

// A missing or broken file must not block a normal sign-in.
func (s *site) restoreLogins() {
	data, err := boundedFile(s.rememberedPath(), 16384)
	var entries []rememberedLogin
	if err != nil || json.Unmarshal(data, &entries) != nil || len(entries) > maxRemembered {
		return
	}
	now := s.now()
	accounts := append([]*account{s.admin}, s.viewers...)
	for _, rec := range entries {
		digest, de := hex.DecodeString(rec.Digest)
		proof, pe := hex.DecodeString(rec.Binding)
		end := time.Unix(rec.Until, 0)
		if de != nil || pe != nil || len(digest) != 32 || !end.After(now) || end.After(now.Add(rememberedTTL)) {
			continue
		}
		for _, a := range accounts {
			if hmac.Equal(proof, s.binding(rec, a)) {
				s.sessions[[32]byte(digest)] = session{admin: a == s.admin, remembered: a, expires: end}
				break
			}
		}
	}
}

// Caller holds authMu. No file writes while reading the live feed.
func (s *site) saveLoginsLocked() error {
	entries := make([]rememberedLogin, 0, maxRemembered)
	for key, u := range s.sessions {
		if u.remembered == nil || !s.now().Before(u.expires) {
			continue
		}
		record := rememberedLogin{Digest: hex.EncodeToString(key[:]), Until: u.expires.Unix()}
		record.Binding = hex.EncodeToString(s.binding(record, u.remembered))
		entries = append(entries, record)
	}
	return saveJSON(s.rememberedPath(), entries)
}
