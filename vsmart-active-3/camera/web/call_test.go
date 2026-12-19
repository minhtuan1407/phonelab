package main

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCallUsesOneOwnerForBothDirections(t *testing.T) {
	b := startTestBroker(t)
	s, err := newSite(testConfigWithFamily(t, b))
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.reply = func(command string) string {
		fields := strings.Fields(command)
		switch fields[0] {
		case "CALLSTART", "TALKDATA", "TALKSTOP":
			return brokerReply(200, `{"active":true}`)
		case "CALLLISTEN":
			if len(fields) != 3 {
				return brokerReply(400, `{}`)
			}
			cursor, _ := strconv.Atoi(fields[2])
			packet := make([]byte, 4+audioChunkBytes)
			binary.BigEndian.PutUint32(packet, uint32(cursor)+1)
			return brokerReply(200, string(packet))
		}
		return brokerReply(400, `{}`)
	}
	b.mu.Unlock()
	const rawID = "0123456789abcdef"
	var previous string
	for _, c := range []*http.Cookie{signIn(t, s), loginCookie(t, s, familyLogin)} {
		start := len(b.observed())
		headers := map[string]string{"X-Camera-Request": "1", "X-Talk-ID": rawID, "X-Camera-Call": "1"}
		if w := request(s, "POST", "/api/audio/talk/start", "", c, headers); w.Code != 200 {
			t.Fatalf("start: %d", w.Code)
		}
		if w := request(s, "POST", "/api/audio/listen?after=0", "", c, headers); w.Code != 200 || w.Body.Len() != 6404 || w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("call audio: status %d size %d", w.Code, w.Body.Len())
		}
		headers["X-Camera-Listen-Stream"] = "1"
		if w := request(s, "POST", "/api/audio/listen?after=1", "", c, headers); w.Code != 200 || w.Body.Len() != 10*6404 || binary.BigEndian.Uint32(w.Body.Bytes()) != 2 {
			t.Fatalf("stream: %d, %d", w.Code, w.Body.Len())
		}
		delete(headers, "X-Camera-Listen-Stream")
		delete(headers, "X-Camera-Call")
		headers["Content-Type"] = "application/octet-stream"
		if w := request(s, "POST", "/api/audio/talk/data", "xy", c, headers); w.Code != 200 {
			t.Fatal("call audio upload failed")
		}
		if w := request(s, "POST", "/api/audio/talk/stop", "", c, headers); w.Code != 200 {
			t.Fatal("call hangup failed")
		}
		got := b.observed()[start:]
		owner, ok := strings.CutPrefix(got[0], "CALLSTART ")
		if !ok || len(owner) != 16 || owner == rawID || owner == previous {
			t.Fatal("call owner did not bind to the authenticated session")
		}
		for i := 0; i < 11; i++ {
			if got[i+1] != "CALLLISTEN "+owner+" "+strconv.Itoa(i) {
				t.Fatalf("room audio command %d: %q", i, got[i+1])
			}
		}
		if got[12] != "TALKDATA "+owner+" 2" || got[13] != "TALKSTOP "+owner {
			t.Fatal("call did not use the same authenticated owner in both directions")
		}
		previous = owner
	}
}

func TestCallRejectsInvalidScopeBeforePhone(t *testing.T) {
	s, b, _ := testSite(t)
	c := signIn(t, s)
	for _, tc := range []struct{ path, mode, id string }{
		{"/api/audio/listen?after=0", "1", ""},
		{"/api/audio/listen?after=0", "1", "0123456789abcdeF"},
		{"/api/audio/listen?after=0", "0", "0123456789abcdef"},
		{"/api/audio/talk/start", "1, 1", "0123456789abcdef"},
		{"/api/audio/talk/start?other=1", "1", "0123456789abcdef"},
		{"/api/audio/talk/stop", "1", "0123456789abcdef"},
	} {
		h := map[string]string{"X-Camera-Request": "1", "X-Camera-Call": tc.mode, "X-Talk-ID": tc.id}
		if w := request(s, "POST", tc.path, "", c, h); w.Code != 400 {
			t.Errorf("%s incorrect mode or id: %d", tc.path, w.Code)
		}
	}
	if len(b.observed()) != 0 {
		t.Fatal("invalid call request reached Android")
	}
}

func TestCallWaitsForConcurrentViewersBeforeForwardingAudioOnce(t *testing.T) {
	s, broker, _ := testSite(t)
	broker.mu.Lock()
	broker.reply = func(string) string { return brokerReply(200, `{"active":true}`) }
	broker.mu.Unlock()
	for i := 0; i < cap(s.bridge.inFlight); i++ {
		s.bridge.inFlight <- struct{}{}
	}
	const cmd = "TALKDATA 0123456789abcdef 2"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.bridge.exchange(ctx, cmd, []byte{1, 2})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("call ended during temporary bridge congestion: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	<-s.bridge.inFlight
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := broker.observed(); len(got) != 1 || got[0] != cmd {
		t.Fatalf("unexpected forwarded commands: %v", got)
	}
	s.bridge.inFlight <- struct{}{}
	abort, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if _, err := s.bridge.request(abort, "TALKSTOP 0123456789abcdef"); !errors.Is(err, errBridgeBusy) || abort.Err() == nil {
		t.Fatal("a waiting audio command should honor cancellation")
	}
	if len(broker.observed()) != 1 {
		t.Fatal("cancelled command reached the handset")
	}
}
