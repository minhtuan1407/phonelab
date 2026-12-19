package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxVideoGroup = 2 << 20

func (s *site) liveVideo(w http.ResponseWriter, r *http.Request, command string) {
	ctx := r.Context()
	deadline := time.Now().Add(650 * time.Millisecond)
	for {
		reply, err := s.bridge.request(ctx, command)
		if err != nil || reply.status != 503 || strings.HasSuffix(command, " 0") || time.Now().After(deadline) {
			writeCameraReply(w, reply, err)
			return
		}
		var status struct {
			State, Thermal             string
			VideoActive, VideoEligible bool
		}
		if json.Unmarshal(reply.body, &status) != nil || !status.VideoActive || !status.VideoEligible ||
			status.State != "live" || status.Thermal != "normal" {
			writeCameraReply(w, reply, nil)
			return
		}
		// Keep the phone's bridge slots available for audio and other viewers between attempts.
		select {
		case <-ctx.Done():
			return
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func videoCommand(query string) (string, bool) {
	if len(query) > 64 {
		return "", false
	}
	q, err := url.ParseQuery(query)
	if err != nil || len(q) != 2 || len(q["generation"]) != 1 || len(q["after"]) != 1 {
		return "", false
	}
	generation, after := q.Get("generation"), q.Get("after")
	canonical := func(s string, bits int) bool {
		n, err := strconv.ParseUint(s, 10, bits)
		return err == nil && strconv.FormatUint(n, 10) == s
	}
	if !canonical(generation, 53) || !canonical(after, 32) {
		return "", false
	}
	return "VIDEO " + generation + " " + after, true
}

// Each group starts at a decoder refresh point and can be viewed on its own.
func validVideoGroup(body []byte) bool {
	if len(body) < 4 || len(body) > maxVideoGroup || binary.BigEndian.Uint32(body) == 0 {
		return false
	}
	units := body[4:]
	var previous uint32
	count := 0
	for len(units) > 0 {
		if len(units) < 8 || count >= 150 {
			return false
		}
		size := binary.BigEndian.Uint32(units)
		pts := binary.BigEndian.Uint32(units[4:])
		units = units[8:]
		if size < 4 || size > uint32(len(units)) || pts > 2_000_000 ||
			(count == 0 && pts != 0) || (count > 0 && pts <= previous) {
			return false
		}
		au := units[:size]
		startLength := 3
		if bytes.HasPrefix(au, []byte{0, 0, 0, 1}) {
			startLength = 4
		} else if !bytes.HasPrefix(au, []byte{0, 0, 1}) {
			return false
		}
		if len(au) <= startLength || au[startLength]&0x80 != 0 {
			return false
		}
		if count == 0 && !hasVideoHeaders(au) {
			return false
		}
		count++
		previous = pts
		units = units[size:]
	}
	return count > 0
}

func hasVideoHeaders(au []byte) bool {
	var sps, pps bool
	start := []byte{0, 0, 1}
	for {
		i := bytes.Index(au, start)
		if i < 0 || i+3 >= len(au) {
			return false
		}
		au = au[i+3:]
		switch au[0] & 31 {
		case 7:
			sps = true
		case 8:
			pps = true
		case 5:
			return sps && pps
		}
		au = au[1:]
	}
}
