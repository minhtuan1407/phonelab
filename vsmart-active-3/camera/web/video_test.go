package main

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
)

func TestLiveVideoOnlyRelaysAnAuthenticatedBoundedGroup(t *testing.T) {
	s, b, _ := testSite(t)
	cookie := signIn(t, s)
	path := "/api/video?generation=42&after=0"
	if w := request(s, "GET", path, "", nil, nil); w.Code != 401 {
		t.Fatalf("unauthenticated response: %d", w.Code)
	}
	for _, query := range []string{"", "generation=42", "generation=42&after=-1", "generation=42&after=01", "generation=9007199254740992&after=0", "generation=0&after=4294967296", "generation=42&after=0&after=1"} {
		if w := request(s, "GET", "/api/video?"+query, "", cookie, nil); w.Code != 400 {
			t.Fatalf("query %q returned %d", query, w.Code)
		}
	}
	if len(b.observed()) != 0 {
		t.Fatalf("invalid requests reached the camera: %v", b.observed())
	}
	key := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 31, 0, 0, 1, 0x68, 1, 0, 0, 1, 0x65, 42}
	unit := func(pts uint32, data []byte) []byte {
		p := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
		p = binary.BigEndian.AppendUint32(p, pts)
		return append(p, data...)
	}
	packet := func(units ...[]byte) []byte {
		body := binary.BigEndian.AppendUint32(nil, 7)
		for _, u := range units {
			body = append(body, u...)
		}
		return body
	}
	good := packet(unit(0, key), unit(16667, []byte{0, 0, 1, 0x41, 42}))
	for _, tc := range []struct {
		body []byte
		code int
	}{
		{good, 200}, {good[:len(good)-1], 502}, {packet(unit(1, key)), 502}, {packet(unit(0, []byte{0, 0, 1, 0x41})), 502},
		{packet(unit(0, key), unit(0, key)), 502}, {packet(unit(0, key), unit(2000001, key)), 502},
		{packet(unit(0, key), unit(16667, []byte{0, 0, 0, 1})), 502},
		{make([]byte, 2<<20+1), 502},
	} {
		b.mu.Lock()
		b.reply = func(command string) string {
			if command != "VIDEO 42 0" {
				return brokerReply(400, `{"error":"wrong command"}`)
			}
			return brokerReply(200, string(tc.body))
		}
		b.mu.Unlock()
		w := request(s, "GET", path, "", cookie, nil)
		if w.Code != tc.code || w.Code == 200 && (w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Content-Length") != strconv.Itoa(len(good)) || !bytes.Equal(w.Body.Bytes(), good) || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("video reply length=%d status=%d", len(tc.body), w.Code)
		}
	}
	b.mu.Lock()
	b.reply = func(string) string { return brokerReply(503, `{"error":"Opening camera"}`) }
	b.mu.Unlock()
	if w := request(s, "GET", path, "", cookie, nil); w.Code != 503 || !strings.Contains(w.Body.String(), "Opening camera") {
		t.Fatalf("lost camera status: %d %s", w.Code, w.Body)
	}

	// A client ready for the next GOP should not spend an extra Wi-Fi round trip
	// on an empty poll when the encoder is already producing live groups.
	polls := 0
	b.mu.Lock()
	b.reply = func(command string) string {
		if command != "VIDEO 42 6" {
			return brokerReply(400, `{"error":"wrong cursor"}`)
		}
		polls++
		if polls == 1 {
			return brokerReply(503, `{"state":"live","videoActive":true,"videoEligible":true,"thermal":"normal"}`)
		}
		return brokerReply(200, string(good))
	}
	b.mu.Unlock()
	if w := request(s, "GET", "/api/video?generation=42&after=6", "", cookie, nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), good) {
		t.Fatalf("next group did not reach the waiting viewer: %d", w.Code)
	}
}
