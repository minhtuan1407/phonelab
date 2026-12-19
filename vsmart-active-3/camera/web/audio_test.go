package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestListenStreamFlushesEachPacketAndStopsAtItsLimit(t *testing.T) {
	s, b, cfg := testSite(t)
	cookie := signIn(t, s)
	second := make(chan struct{})
	release := make(chan struct{})
	b.mu.Lock()
	b.reply = func(command string) string {
		cursor, _ := strconv.ParseUint(strings.TrimPrefix(command, "LISTEN "), 10, 32)
		seq := uint32(cursor) + 1
		if seq == 0 {
			seq = 1
		}
		if seq == 2 {
			close(second)
			<-release
		}
		packet := make([]byte, 6404)
		binary.BigEndian.PutUint32(packet, seq)
		return brokerReply(200, string(packet))
	}
	b.mu.Unlock()
	server := httptest.NewTLSServer(s)
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	req, _ := http.NewRequest("POST", server.URL+"/api/audio/listen?after=4294967295", nil)
	req.Host = cfg.Address
	req.AddCookie(cookie)
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("X-Camera-Request", "1")
	req.Header.Set("X-Camera-Listen-Stream", "1")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Camera-Listen-Stream") != "1" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("stream not negotiated: %d", resp.StatusCode)
	}
	first := make([]byte, 6404)
	if _, err := io.ReadFull(resp.Body, first); err != nil || binary.BigEndian.Uint32(first) != 1 {
		t.Fatalf("first complete packet not delivered while second is held: %v", err)
	}
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("second packet not requested")
	}
	close(release)
	rest, err := io.ReadAll(resp.Body)
	if err != nil || len(rest) != 9*6404 {
		t.Fatalf("remaining stream length %d: %v", len(rest), err)
	}
	for i := 0; i < 9; i++ {
		if seq := binary.BigEndian.Uint32(rest[i*6404:]); seq != uint32(i+2) {
			t.Fatalf("out of order packet %d", seq)
		}
	}
	if got := len(b.observed()); got != 10 {
		t.Fatalf("stream continued past its limit: %d", got)
	}
}

func TestListenStreamPreservesAudioFailuresAndReaderLimit(t *testing.T) {
	s, b, _ := testSite(t)
	cookie := signIn(t, s)
	h := map[string]string{"X-Camera-Request": "1", "X-Camera-Listen-Stream": "1"}
	if w := request(s, "POST", "/api/audio/listen?after=0", "", nil, h); w.Code != 401 {
		t.Fatalf("unauthenticated stream: %d", w.Code)
	}
	if w := request(s, "POST", "/api/audio/listen?after=0", "", cookie, map[string]string{"X-Camera-Listen-Stream": "1"}); w.Code != 403 {
		t.Fatalf("stream without request proof: %d", w.Code)
	}
	h["X-Camera-Listen-Stream"] = "500"
	if w := request(s, "POST", "/api/audio/listen?after=0", "", cookie, h); w.Code != 400 {
		t.Fatalf("unbounded stream request: %d", w.Code)
	}
	h["X-Camera-Listen-Stream"] = "1"
	for i := 0; i < cap(s.audioReaders); i++ {
		s.audioReaders <- struct{}{}
	}
	w := request(s, "POST", "/api/audio/listen?after=0", "", cookie, h)
	if w.Code != 429 || len(b.observed()) != 0 {
		t.Fatal("full listener pool reached the phone")
	}
	<-s.audioReaders
	b.mu.Lock()
	b.reply = func(command string) string {
		if command == "LISTEN 0" {
			packet := make([]byte, 6404)
			binary.BigEndian.PutUint32(packet, 7)
			return brokerReply(200, string(packet))
		}
		return brokerReply(409, `{"error":"Another person is talking"}`)
	}
	b.mu.Unlock()
	w = request(s, "POST", "/api/audio/listen?after=0", "", cookie, h)
	if w.Code != 200 || w.Body.Len() != 6404 || fmt.Sprint(b.observed()) != "[LISTEN 0 LISTEN 7]" {
		t.Fatal("a midstream failure must end the stream on a packet boundary")
	}
	if w = request(s, "POST", "/api/audio/listen?after=7", "", cookie, h); w.Code != 409 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("next listener did not receive the cause: %d", w.Code)
	}
}

func TestClosingListenStreamReleasesReaderAndStopsNativePolls(t *testing.T) {
	s, b, cfg := testSite(t)
	cookie := signIn(t, s)
	second, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	b.mu.Lock()
	b.reply = func(command string) string {
		if command != "LISTEN 0" {
			close(second)
			<-release
		}
		packet := make([]byte, 6404)
		binary.BigEndian.PutUint32(packet, 32)
		return brokerReply(200, string(packet))
	}
	b.mu.Unlock()
	server := httptest.NewTLSServer(s)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/audio/listen?after=0", nil)
	req.Host = cfg.Address
	req.AddCookie(cookie)
	req.Header.Set("X-Camera-Request", "1")
	req.Header.Set("X-Camera-Listen-Stream", "1")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("second native listen never started")
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for len(s.audioReaders) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(s.audioReaders) != 0 || len(s.bridge.inFlight) != 0 {
		t.Fatal("abandoned stream retained its listener or native bridge slot")
	}
}

func TestAudioAuthenticatesBothRolesAndBindsEachTalkToItsSession(t *testing.T) {
	b := startTestBroker(t)
	s, err := newSite(testConfigWithFamily(t, b))
	if err != nil {
		t.Fatal(err)
	}
	admin, family := signIn(t, s), loginCookie(t, s, familyLogin)
	chunk := make([]byte, 6404)
	binary.BigEndian.PutUint32(chunk, 32)
	for i := 4; i < len(chunk); i++ {
		chunk[i] = byte(i)
	}
	b.mu.Lock()
	b.reply = func(command string) string {
		if command == "LISTEN 31" {
			return brokerReply(200, string(chunk))
		}
		return brokerReply(200, `{"ok":true}`)
	}
	b.mu.Unlock()
	id := "f01700112233abcd"
	headers := map[string]string{"Origin": testOrigin, "X-Camera-Request": "1", "X-Talk-ID": id, "Content-Type": "application/octet-stream"}
	w := request(s, "POST", "/api/audio/listen?after=31", "", family, headers)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Cache-Control") != "no-store" || !bytes.Equal(w.Body.Bytes(), chunk) {
		t.Fatalf("microphone packet failed: HTTP %d", w.Code)
	}
	for _, cookie := range []*http.Cookie{family, admin} {
		if w := request(s, "POST", "/api/audio/talk/start", "", cookie, headers); w.Code != 200 {
			t.Fatalf("talk start %d", w.Code)
		}
		if w := request(s, "POST", "/api/audio/talk/data", string(chunk[4:]), cookie, headers); w.Code != 200 {
			t.Fatalf("talk data %d", w.Code)
		}
		if w := request(s, "POST", "/api/audio/talk/stop", "", cookie, headers); w.Code != 200 {
			t.Fatalf("talk stop %d", w.Code)
		}
	}
	got := b.observed()
	if len(got) != 7 {
		t.Fatal("incorrect broker command count", len(got))
	}
	for _, i := range []int{1, 4} {
		fields := strings.Fields(got[i])
		if len(fields) != 2 || fields[0] != "TALKSTART" || len(fields[1]) != 16 || fields[1] == id || got[i+1] != "TALKDATA "+fields[1]+" 6400" || got[i+2] != "TALKSTOP "+fields[1] {
			t.Error("talk owner binding or framing incorrect")
		}
	}
	if got[1] == got[4] {
		t.Fatal("two browser sessions produced the same talk owner")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !bytes.Equal(b.audioPacket, chunk[4:]) {
		t.Fatal("binary talk payload corrupted")
	}
}

func TestAudioRejectsUntrustedOrMalformedInputBeforeReachingPhone(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	h := map[string]string{"Origin": testOrigin, "X-Camera-Request": "1", "X-Talk-ID": "0123456789abcdef", "Content-Type": "application/octet-stream"}
	for _, tc := range []struct {
		path, method, body string
		code               int
	}{
		{"/api/audio/listen?after=0", "GET", "", 405}, {"/api/audio/listen", "POST", "", 400},
		{"/api/audio/listen?after=1&after=2", "POST", "", 400}, {"/api/audio/listen?after=4294967296", "POST", "", 400},
		{"/api/audio/listen?after=01", "POST", "", 400}, {"/api/audio/listen?after=0", "POST", "nonempty", 400},
		{"/api/audio/talk/start", "POST", "extra", 400}, {"/api/audio/talk/stop?x=1", "POST", "", 400},
		{"/api/audio/talk/data", "POST", "", 400}, {"/api/audio/talk/data", "POST", "x", 400},
		{"/api/audio/talk/data", "POST", strings.Repeat("x", 12802), 413},
	} {
		if w := request(s, tc.method, tc.path, tc.body, c, h); w.Code != tc.code {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.code)
		}
	}
	for _, path := range []string{"/api/audio/listen?after=0", "/api/audio/talk/start", "/api/audio/talk/stop", "/api/audio/talk/data"} {
		if w := request(s, "POST", path, "", nil, h); w.Code != 401 {
			t.Errorf("%s unauth: %d", path, w.Code)
		}
		if w := request(s, "POST", path, "", c, nil); w.Code != 403 {
			t.Errorf("%s missing proof: %d", path, w.Code)
		}
	}
	for name, bad := range map[string]string{"Origin": "https://different.example", "X-Talk-ID": "0123456789abcdeF", "Content-Type": "text/plain"} {
		old := h[name]
		h[name] = bad
		w := request(s, "POST", "/api/audio/talk/data", "xy", c, h)
		h[name] = old
		want := map[string]int{"Origin": 403, "X-Talk-ID": 400, "Content-Type": 415}[name]
		if w.Code != want {
			t.Errorf("%s: got %d want %d", name, w.Code, want)
		}
	}
	if len(b.observed()) != 0 {
		t.Fatal("rejected requests reached the phone")
	}
}

func TestTalkRelaysTwoContiguousBlocksInOneRequest(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	headers := map[string]string{"X-Camera-Request": "1", "Content-Type": "application/octet-stream", "X-Talk-ID": "f017001122339abc"}
	data := strings.Repeat("ab", 3200) + strings.Repeat("cd", 3200)
	b.mu.Lock()
	b.reply = func(command string) string { return brokerReply(200, `{"active":true}`) }
	b.mu.Unlock()
	if got := request(s, "POST", "/api/audio/talk/data", data, c, headers); got.Code != 200 {
		t.Fatalf("two-block talk request: %d", got.Code)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if string(b.audioPacket) != data {
		t.Fatal("two-block speech lost its order or content")
	}
}

func TestAudioReadsOnlyExactPcmAndAcceptsJsonErrors(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	h := map[string]string{"Origin": testOrigin, "X-Camera-Request": "1"}
	for _, tc := range []struct {
		wire string
		code int
	}{
		{brokerReply(200, string(make([]byte, 6404))), 502},
		{brokerReply(200, string(make([]byte, 6402))), 502},
		{brokerReply(409, `{"error":"Another person is talking"}`), 409},
		{brokerReply(503, `{"error":"Phone is cooling down"}`), 503},
		{brokerReply(503, string(make([]byte, 6404))), 502},
	} {
		b.mu.Lock()
		b.reply = func(string) string { return tc.wire }
		b.mu.Unlock()
		w := request(s, "POST", "/api/audio/listen?after=0", "", c, h)
		if w.Code != tc.code {
			t.Errorf("audio reply: got %d want %d", w.Code, tc.code)
		}
	}
}
