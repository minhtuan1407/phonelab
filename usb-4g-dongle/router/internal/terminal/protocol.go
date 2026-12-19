package terminal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"
	"unicode/utf8"
)

const MaxChunk = 4096
const maxFrame = 8192

var ErrBusy = errors.New("terminal_busy")
var ErrUnavailable = errors.New("terminal_unavailable")
var ErrInvalid = errors.New("invalid_terminal_message")

type Size struct {
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
}

func (s Size) Valid() bool {
	return s.Columns >= 20 && s.Columns <= 240 && s.Rows >= 5 && s.Rows <= 120
}

type Session interface {
	Read() ([]byte, error)
	Write([]byte) error
	Resize(Size) error
	Close() error
}

type frame struct {
	Type    string `json:"type"`
	Data    []byte `json:"data,omitempty"`
	Columns uint16 `json:"columns,omitempty"`
	Rows    uint16 `json:"rows,omitempty"`
	Code    string `json:"code,omitempty"`
}

func (f frame) size() Size           { return Size{f.Columns, f.Rows} }
func (f frame) dimensionsOnly() bool { return f.size().Valid() && len(f.Data) == 0 && f.Code == "" }

type wire struct {
	conn   net.Conn
	reader *bufio.Reader
	mu     sync.Mutex
}

func newWire(conn net.Conn) *wire {
	return &wire{conn: conn, reader: bufio.NewReaderSize(conn, maxFrame+1)}
}
func (w *wire) read() (frame, error) {
	var f frame
	data, err := w.reader.ReadSlice('\n')
	if err != nil {
		return f, err
	}
	if len(data) > maxFrame || !utf8.Valid(data) {
		return f, ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.Decode(new(any)) != io.EOF || len(f.Data) > MaxChunk {
		return frame{}, ErrInvalid
	}
	return f, nil
}
func (w *wire) write(f frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return json.NewEncoder(w.conn).Encode(f)
}
