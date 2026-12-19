package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	maxFrame = 8 << 20
	// Each 200 ms intercom packet contains 3,200 little-endian samples at 16 kHz.
	audioChunkBytes = 6400
)

var (
	errBridgeUnavailable = errors.New("camera bridge unavailable")
	errBridgeBusy        = errors.New("camera bridge busy")
	errBridgeReply       = errors.New("invalid camera bridge reply")
	errBridgeAuth        = errors.New("camera bridge rejected service authentication")
)

type cameraBridge struct {
	address      string
	token        string
	inFlight     chan struct{}
	audioWaiters chan struct{}
}

type cameraReply struct {
	status    int
	mediaType string
	body      []byte
}

func (b *cameraBridge) request(ctx context.Context, command string) (cameraReply, error) {
	return b.exchange(ctx, command, nil)
}

// Camera frames and call audio share four Android connections. Let a call wait out
// a burst of frame transfers before sending its command to Android exactly once.
func (b *cameraBridge) acquire(ctx context.Context, verb string) bool {
	select {
	case b.inFlight <- struct{}{}:
		return true
	default:
	}
	switch verb {
	case "CALLSTART", "CALLLISTEN", "TALKDATA", "TALKSTOP":
	default:
		return false
	}
	select {
	case b.audioWaiters <- struct{}{}:
		defer func() { <-b.audioWaiters }()
	default:
		return false
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case b.inFlight <- struct{}{}:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

func (b *cameraBridge) exchange(ctx context.Context, command string, payload []byte) (cameraReply, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	verb, _, _ := strings.Cut(command, " ")
	if !b.acquire(ctx, verb) {
		return cameraReply{}, errBridgeBusy
	}
	defer func() { <-b.inFlight }()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp4", b.address)
	if err != nil {
		return cameraReply{}, errBridgeUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return cameraReply{}, errBridgeUnavailable
	}
	// Forward a talk header and its PCM together on the guest-to-Android link.
	request := net.Buffers{[]byte("TOKEN " + b.token + "\n" + command + "\n")}
	if len(payload) != 0 {
		request = append(request, payload)
	}
	if _, err := request.WriteTo(conn); err != nil {
		return cameraReply{}, errBridgeUnavailable
	}
	reply, err := readCameraReply(conn, verb)
	if err == nil && (reply.status == 401 || reply.status == 403) {
		return cameraReply{}, errBridgeAuth
	}
	return reply, err
}

func readCameraReply(conn net.Conn, verb string) (cameraReply, error) {
	r := bufio.NewReaderSize(conn, 128)
	line, err := r.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return cameraReply{}, errBridgeReply
		}
		return cameraReply{}, errBridgeUnavailable
	}
	codeText, lengthText, ok := strings.Cut(string(line[:len(line)-1]), " ")
	code, codeErr := strconv.Atoi(codeText)
	length, lengthErr := strconv.Atoi(lengthText)
	if !ok || len(codeText) != 3 || codeErr != nil || codeText != strconv.Itoa(code) ||
		(code != 200 && (code < 400 || code > 599)) || lengthErr != nil ||
		length < 1 || length > maxFrame || lengthText != strconv.Itoa(length) {
		return cameraReply{}, errBridgeReply
	}
	isJPEG := verb == "FRAME" && code == 200
	isAudio := (verb == "LISTEN" || verb == "CALLLISTEN") && code == 200
	isVideo := verb == "VIDEO" && code == 200
	if (isAudio && length != 4+audioChunkBytes) || (isVideo && length > maxVideoGroup) || (!isJPEG && !isAudio && !isVideo && length > 32<<10) {
		return cameraReply{}, errBridgeReply
	}
	body := make([]byte, length)
	if _, err = io.ReadFull(r, body); err != nil {
		return cameraReply{}, errBridgeReply
	}
	// Each connection carries exactly one reply and the broker closes it immediately.
	if _, err = r.ReadByte(); err != io.EOF {
		return cameraReply{}, errBridgeReply
	}
	mediaType := "application/json"
	if isJPEG {
		if len(body) < 4 || !bytes.HasPrefix(body, []byte{0xff, 0xd8}) || !bytes.HasSuffix(body, []byte{0xff, 0xd9}) {
			return cameraReply{}, errBridgeReply
		}
		mediaType = "image/jpeg"
	} else if isVideo {
		if !validVideoGroup(body) {
			return cameraReply{}, errBridgeReply
		}
		mediaType = "application/octet-stream"
	} else if isAudio {
		if binary.BigEndian.Uint32(body[:4]) == 0 {
			return cameraReply{}, errBridgeReply
		}
		mediaType = "application/octet-stream"
	} else {
		payload := bytes.TrimSpace(body)
		if len(payload) == 0 || payload[0] != '{' || !json.Valid(payload) {
			return cameraReply{}, errBridgeReply
		}
	}
	return cameraReply{status: code, mediaType: mediaType, body: body}, nil
}
