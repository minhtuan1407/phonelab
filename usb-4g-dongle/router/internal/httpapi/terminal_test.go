package httpapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"homelab/ufi-router/internal/terminal"
)

type memoryTerminal struct {
	output chan []byte
	input  chan []byte
	sizes  chan terminal.Size
	closed chan struct{}
	once   sync.Once
}

func newMemoryTerminal() *memoryTerminal {
	return &memoryTerminal{make(chan []byte, 4), make(chan []byte, 4), make(chan terminal.Size, 4), make(chan struct{}), sync.Once{}}
}
func (m *memoryTerminal) Read() ([]byte, error) {
	select {
	case data := <-m.output:
		return data, nil
	case <-m.closed:
		return nil, io.EOF
	}
}
func (m *memoryTerminal) Write(data []byte) error {
	m.input <- append([]byte(nil), data...)
	return nil
}
func (m *memoryTerminal) Resize(size terminal.Size) error { m.sizes <- size; return nil }
func (m *memoryTerminal) Close() error                    { m.once.Do(func() { close(m.closed) }); return nil }

func wsDial(s *testSite, token, origin string, authenticated bool) (*websocket.Conn, *http.Response, error) {
	headers := http.Header{}
	if origin != "" {
		headers.Set("Origin", origin)
	}
	u, _ := url.Parse(s.server.URL)
	if authenticated {
		for _, cookie := range s.client.Jar.Cookies(u) {
			headers.Add("Cookie", cookie.String())
		}
	}
	d := websocket.Dialer{TLSClientConfig: s.server.Client().Transport.(*http.Transport).TLSClientConfig, Subprotocols: []string{"ufi-terminal", "csrf." + token}}
	return d.Dial("wss"+strings.TrimPrefix(s.server.URL, "https")+"/api/terminal?columns=80&rows=24", headers)
}

func TestTerminalRequiresLoginExactOriginAndCSRFBeforeOpeningShell(t *testing.T) {
	var calls atomic.Int32
	s := newSite(t, func(context.Context, terminal.Size) (terminal.Session, error) {
		calls.Add(1)
		return newMemoryTerminal(), nil
	})
	token := s.login(t)
	for _, item := range []struct {
		auth          bool
		token, origin string
		status        int
	}{{false, token, s.server.URL, 401}, {true, "wrong", s.server.URL, 403}, {true, token, "https://untrusted.invalid", 403}, {true, token, "", 403}} {
		conn, response, err := wsDial(s, item.token, item.origin, item.auth)
		if conn != nil {
			conn.Close()
		}
		if err == nil || response == nil || response.StatusCode != item.status {
			t.Fatal("unsafe terminal handshake accepted")
		}
		response.Body.Close()
	}
	if calls.Load() != 0 {
		t.Fatal("rejected request opened a root shell")
	}
}

func TestTerminalProxiesBinaryOutputInputAndValidatedResize(t *testing.T) {
	m := newMemoryTerminal()
	s := newSite(t, func(_ context.Context, size terminal.Size) (terminal.Session, error) {
		if size != (terminal.Size{Columns: 80, Rows: 24}) {
			t.Error("initial size lost")
		}
		return m, nil
	})
	conn, _, err := wsDial(s, s.login(t), s.server.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	// The ready message is public; the CSRF token is not selected as protocol.
	if conn.Subprotocol() != "ufi-terminal" {
		t.Fatal("secret-bearing WebSocket protocol selected")
	}
	_, ready, err := conn.ReadMessage()
	if err != nil || !bytes.Contains(ready, []byte(`"ready"`)) {
		t.Fatal("terminal readiness missing")
	}
	conn.WriteMessage(websocket.BinaryMessage, []byte("printf hello\r"))
	select {
	case data := <-m.input:
		if string(data) != "printf hello\r" {
			t.Fatal("input altered")
		}
	case <-time.After(time.Second):
		t.Fatal("input not forwarded")
	}
	conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","columns":100,"rows":35}`))
	select {
	case size := <-m.sizes:
		if size != (terminal.Size{Columns: 100, Rows: 35}) {
			t.Fatal("resize altered")
		}
	case <-time.After(time.Second):
		t.Fatal("resize not forwarded")
	}
	m.output <- []byte{0xe2, 0x9c}
	m.output <- []byte{0x93}
	var output []byte
	for len(output) < 3 {
		kind, data, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage {
			t.Fatal("terminal byte output corrupted")
		}
		output = append(output, data...)
	}
	if string(output) != "✓" {
		t.Fatal("split Unicode output corrupted")
	}
}

func TestTerminalClosesAfterLogoutOrSessionExpiry(t *testing.T) {
	for _, expire := range []bool{false, true} {
		m := newMemoryTerminal()
		s := newSite(t, func(context.Context, terminal.Size) (terminal.Session, error) { return m, nil })
		token := s.login(t)
		conn, _, err := wsDial(s, token, s.server.URL, true)
		if err != nil {
			t.Fatal(err)
		}
		conn.ReadMessage()
		if expire {
			s.clock.Add(int64(31 * time.Minute))
		} else {
			code, _, _ := s.request(t, "POST", "/api/logout", "{}", token, s.server.URL)
			if code != 200 {
				t.Fatal("logout rejected")
			}
		}
		select {
		case <-m.closed:
		case <-time.After(3 * time.Second):
			t.Fatal("revoked login retained a root shell")
		}
		conn.Close()
	}
}

func TestTerminalRejectsMalformedResizeAndOversizedInput(t *testing.T) {
	for _, item := range []struct {
		kind int
		data []byte
	}{{websocket.TextMessage, []byte(`{"type":"resize","columns":0,"rows":24}`)}, {websocket.TextMessage, []byte(`{"type":"input","command":"unsafe"}`)}, {websocket.BinaryMessage, make([]byte, 4097)}} {
		m := newMemoryTerminal()
		s := newSite(t, func(context.Context, terminal.Size) (terminal.Session, error) { return m, nil })
		conn, _, err := wsDial(s, s.login(t), s.server.URL, true)
		if err != nil {
			t.Fatal(err)
		}
		conn.ReadMessage()
		conn.WriteMessage(item.kind, item.data)
		select {
		case <-m.closed:
		case <-time.After(3 * time.Second):
			t.Fatal("invalid terminal frame kept session open")
		}
		conn.Close()
	}
}
