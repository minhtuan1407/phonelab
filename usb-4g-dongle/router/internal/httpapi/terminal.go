package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"homelab/ufi-router/internal/terminal"
)

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	login, ok := s.loggedIn(r)
	if !ok {
		failure(w, 401, "authentication_required")
		return
	}
	verified := false
	for _, protocol := range websocket.Subprotocols(r) {
		if strings.HasPrefix(protocol, "csrf.") && subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(protocol, "csrf.")), []byte(login.csrf)) == 1 {
			verified = true
		}
	}
	if !verified || r.Header.Get("Origin") != "https://"+r.Host || !sameOrigin(r) {
		failure(w, 403, "request_verification_failed")
		return
	}
	if s.config.OpenTerminal == nil {
		failure(w, 503, "terminal_unavailable")
		return
	}
	columns, e1 := strconv.ParseUint(r.URL.Query().Get("columns"), 10, 16)
	rows, e2 := strconv.ParseUint(r.URL.Query().Get("rows"), 10, 16)
	size := terminal.Size{Columns: uint16(columns), Rows: uint16(rows)}
	if e1 != nil || e2 != nil || !size.Valid() {
		failure(w, 400, "invalid_terminal_size")
		return
	}
	upgrade := websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096, HandshakeTimeout: 3 * time.Second, Subprotocols: []string{"ufi-terminal"}, CheckOrigin: func(*http.Request) bool { return true }, Error: func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
		failure(w, status, "terminal_upgrade_required")
	}}
	ws, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	shell, err := s.config.OpenTerminal(ctx, size)
	cancel()
	if err != nil {
		code := "terminal_unavailable"
		if errors.Is(err, terminal.ErrBusy) {
			code = "terminal_busy"
		}
		ws.SetWriteDeadline(time.Now().Add(time.Second))
		ws.WriteJSON(map[string]string{"type": "error", "code": code})
		return
	}
	var closeOnce sync.Once
	closeSession := func() { closeOnce.Do(func() { shell.Close(); ws.Close() }) }
	defer closeSession()
	if _, ok := s.loggedIn(r); !ok {
		return
	}
	ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if ws.WriteJSON(map[string]string{"type": "ready"}) != nil {
		return
	}
	ws.SetReadLimit(terminal.MaxChunk)
	ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		lastPing := time.Now()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if _, valid := s.loggedIn(r); !valid {
					closeSession()
					return
				}
				if time.Since(lastPing) >= 20*time.Second {
					if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) != nil {
						closeSession()
						return
					}
					lastPing = time.Now()
				}
			}
		}
	}()
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		defer closeSession()
		for {
			data, err := shell.Read()
			if err != nil {
				return
			}
			if len(data) == 0 || len(data) > terminal.MaxChunk {
				return
			}
			ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if ws.WriteMessage(websocket.BinaryMessage, data) != nil {
				return
			}
		}
	}()
	defer func() { closeSession(); <-outputDone }()
	for {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if _, valid := s.loggedIn(r); !valid {
			return
		}
		if kind == websocket.BinaryMessage {
			if len(data) == 0 || shell.Write(data) != nil {
				return
			}
		} else if kind == websocket.TextMessage {
			var resize struct {
				Type    string `json:"type"`
				Columns uint16 `json:"columns"`
				Rows    uint16 `json:"rows"`
			}
			if len(data) > 128 || !utf8.Valid(data) {
				return
			}
			d := json.NewDecoder(bytes.NewReader(data))
			d.DisallowUnknownFields()
			if d.Decode(&resize) != nil || d.Decode(new(any)) != io.EOF || resize.Type != "resize" {
				return
			}
			size := terminal.Size{Columns: resize.Columns, Rows: resize.Rows}
			if !size.Valid() || shell.Resize(size) != nil {
				return
			}
		} else {
			return
		}
	}
}
