package terminal

import (
	"context"
	"io"
	"net"
	"time"
)

type client struct{ wire *wire }

func Dial(ctx context.Context, path string, size Size) (Session, error) {
	if !size.Valid() {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, ErrUnavailable
	}
	w := newWire(conn)
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	if err = w.write(frame{Type: "start", Columns: size.Columns, Rows: size.Rows}); err != nil {
		conn.Close()
		return nil, ErrUnavailable
	}
	f, err := w.read()
	if err != nil || f.Type != "ready" || len(f.Data) != 0 || f.Columns != 0 || f.Rows != 0 || f.Code != "" {
		conn.Close()
		if f.Type == "error" && f.Code == "terminal_busy" {
			return nil, ErrBusy
		}
		return nil, ErrUnavailable
	}
	conn.SetDeadline(time.Time{})
	return &client{wire: w}, nil
}

func (c *client) Read() ([]byte, error) {
	f, err := c.wire.read()
	if err != nil {
		return nil, err
	}
	if f.Type == "exit" {
		return nil, io.EOF
	}
	if f.Type != "output" || len(f.Data) == 0 || f.Columns != 0 || f.Rows != 0 || f.Code != "" {
		return nil, ErrInvalid
	}
	return f.Data, nil
}
func (c *client) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if len(data) > MaxChunk {
		return ErrInvalid
	}
	return c.wire.write(frame{Type: "input", Data: data})
}
func (c *client) Resize(size Size) error {
	if !size.Valid() {
		return ErrInvalid
	}
	return c.wire.write(frame{Type: "resize", Columns: size.Columns, Rows: size.Rows})
}
func (c *client) Close() error { return c.wire.conn.Close() }
