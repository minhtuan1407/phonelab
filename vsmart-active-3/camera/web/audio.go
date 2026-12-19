package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const listenStreamHeader = "X-Camera-Listen-Stream"

// Two tabs can choose the same press ID. Scope the phone's speaker lease to
// both the individual press and its authenticated HTTPS session.
func talkOwner(r *http.Request) (string, bool) {
	values := r.Header.Values("X-Talk-ID")
	if len(values) != 1 || len(values[0]) != 16 || strings.ToLower(values[0]) != values[0] {
		return "", false
	}
	id, err := hex.DecodeString(values[0])
	session, ok := sessionKey(r)
	if err != nil || !ok {
		return "", false
	}
	mac := hmac.New(sha256.New, session[:])
	mac.Write(id)
	return hex.EncodeToString(mac.Sum(nil)[:8]), true
}

func (s *site) audio(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST") || !requestProof(w, r) {
		return
	}
	path := r.URL.Path
	call := r.Header.Values("X-Camera-Call")
	duplex := len(call) != 0
	if duplex && (len(call) != 1 || call[0] != "1" || (path != "/api/audio/listen" && path != "/api/audio/talk/start")) {
		writeError(w, 400, "Invalid call mode.")
		return
	}
	var owner string
	if duplex || path != "/api/audio/listen" {
		var ok bool
		owner, ok = talkOwner(r)
		if !ok || (path != "/api/audio/listen" && r.URL.RawQuery != "") {
			writeError(w, 400, "Invalid talk session.")
			return
		}
	}
	var body []byte
	if path == "/api/audio/talk/data" {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/octet-stream" {
			writeError(w, 415, "Expected a microphone audio packet.")
			return
		}
		// A lagging browser can send two consecutive 200 ms blocks in one round trip.
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 2*audioChunkBytes))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeError(w, 413, "Audio packet too large.")
			} else {
				writeError(w, 400, "Could not read audio packet.")
			}
			return
		}
		if len(body) < 2 || len(body)%2 != 0 {
			writeError(w, 400, "Invalid audio packet.")
			return
		}
	} else if r.Body != nil {
		var one [1]byte
		if n, err := io.ReadFull(r.Body, one[:]); n != 0 || err != io.EOF {
			writeError(w, 400, "Expected an empty request.")
			return
		}
	}
	if path == "/api/audio/listen" {
		stream := r.Header.Values(listenStreamHeader)
		if len(stream) > 0 && (len(stream) != 1 || stream[0] != "1") {
			writeError(w, 400, "Invalid audio stream request.")
			return
		}
		after, ok := strings.CutPrefix(r.URL.RawQuery, "after=")
		cursor, err := strconv.ParseUint(after, 10, 32)
		if !ok || err != nil || strconv.FormatUint(cursor, 10) != after {
			writeError(w, 400, "Invalid audio cursor.")
			return
		}
		// Leave a bridge connection available for playback, frames or thermal status.
		select {
		case s.audioReaders <- struct{}{}:
			defer func() { <-s.audioReaders }()
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, 429, "The phone already has several listeners.")
			return
		}
		command := "LISTEN "
		if duplex {
			command = "CALLLISTEN " + owner + " "
		}
		if len(stream) == 1 {
			s.streamRoomAudio(w, r, command, uint32(cursor))
		} else {
			s.relay(w, r, command+after)
		}
		return
	}
	switch path {
	case "/api/audio/talk/start":
		if duplex {
			s.relay(w, r, "CALLSTART "+owner)
		} else {
			s.relay(w, r, "TALKSTART "+owner)
		}
	case "/api/audio/talk/stop":
		s.relay(w, r, "TALKSTOP "+owner)
	case "/api/audio/talk/data":
		s.relayBody(w, r, "TALKDATA "+owner+" "+strconv.Itoa(len(body)), body)
	}
}

// Ten 200 ms records share a browser round trip. Android still checks permission,
// temperature, the speaker lease and microphone routing for every native request.
func (s *site) streamRoomAudio(w http.ResponseWriter, r *http.Request, command string, cursor uint32) {
	deadline := time.Now().Add(3 * time.Second)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	writer := http.NewResponseController(w)
	_ = writer.SetWriteDeadline(deadline)
	for i := 0; i < 10 && ctx.Err() == nil; i++ {
		reply, err := s.bridge.request(ctx, command+strconv.FormatUint(uint64(cursor), 10))
		if err == nil && reply.status == 200 && binary.BigEndian.Uint32(reply.body) == cursor {
			err = errBridgeReply
		}
		if err != nil || reply.status != 200 {
			if i == 0 {
				writeCameraReply(w, reply, err)
			}
			// After headers, finish at the last complete packet. A renewal receives
			// the current HTTP error without appending diagnostics to the PCM stream.
			return
		}
		if ctx.Err() != nil {
			return
		}
		if i == 0 {
			w.Header().Set(listenStreamHeader, "1")
			w.Header().Set("Content-Type", reply.mediaType)
		}
		if _, err := w.Write(reply.body); err != nil || writer.Flush() != nil {
			return
		}
		cursor = binary.BigEndian.Uint32(reply.body)
	}
}
