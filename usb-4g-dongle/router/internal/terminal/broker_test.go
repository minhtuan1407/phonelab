package terminal

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func brokerFixture(t *testing.T, options Options) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "terminal.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, path, options) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("terminal service did not stop")
		}
	})
	for end := time.Now().Add(time.Second); time.Now().Before(end); {
		if info, err := os.Stat(path); err == nil {
			if info.Mode().Perm() != 0660 {
				t.Fatal("terminal socket is not private")
			}
			return path
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("terminal socket not ready")
	return ""
}

func ownOptions() Options { return Options{AllowedUID: uint32(os.Getuid()), GroupID: os.Getgid()} }

func openFixture(t *testing.T, path string) Session {
	t.Helper()
	s, err := Dial(context.Background(), path, Size{Columns: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func readUntil(t *testing.T, s Session, marker string) string {
	t.Helper()
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var out strings.Builder
		for out.Len() < 65536 {
			data, err := s.Read()
			out.Write(data)
			if strings.Contains(out.String(), marker) || err != nil {
				done <- result{out.String(), err}
				return
			}
		}
		done <- result{out.String(), errors.New("terminal output exceeded test bound")}
	}()
	select {
	case r := <-done:
		if !strings.Contains(r.text, marker) {
			t.Fatal("terminal output missing:", marker, r.err)
		}
		return r.text
	case <-time.After(3 * time.Second):
		s.Close()
		select {
		case r := <-done:
			t.Fatalf("terminal command timed out: %q", r.text)
		case <-time.After(time.Second):
			t.Fatal("terminal command timed out without closing")
		}
		return ""
	}
}

func TestRealPTYSupportsCommandsResizeUnicodeAndInterrupt(t *testing.T) {
	path := brokerFixture(t, ownOptions())
	s := openFixture(t, path)
	if err := s.Write([]byte("stty -echo\rprintf '\\055\\055PTY-OK\\055\\055\\n'\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, s, "--PTY-OK--\r\n")
	if err := s.Resize(Size{Columns: 101, Rows: 37}); err != nil {
		t.Fatal(err)
	}
	s.Write([]byte("stty size\r"))
	readUntil(t, s, "37 101\r\n")
	s.Write([]byte("printf '\\342\\234\\223\\n'\r"))
	readUntil(t, s, "✓\r\n")
	// The foreground child emits readiness after the interactive shell has
	// assigned its process group. Interrupting before that point is racy.
	s.Write([]byte("sh -c \"printf '\\055\\055RUNNING\\055\\055\\n'; exec sleep 30\"\r"))
	readUntil(t, s, "--RUNNING--\r\n")
	s.Write([]byte{3})
	s.Write([]byte("printf '\\055\\055INTERRUPTED\\055\\055\\n'\r"))
	readUntil(t, s, "--INTERRUPTED--\r\n")
	s.Write([]byte("printf '\\055\\055%s\\055\\055\\n' \"$HISTFILE\"\r"))
	readUntil(t, s, "--/dev/null--\r\n")
}

func TestOnlyOneShellAndDisconnectReleasesIt(t *testing.T) {
	path := brokerFixture(t, ownOptions())
	s := openFixture(t, path)
	if other, err := Dial(context.Background(), path, Size{80, 24}); !errors.Is(err, ErrBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatal("second terminal did not report busy", err)
	}
	s.Write([]byte("stty -echo\rprintf '\\nPID:%s\\n' $$\r"))
	out := readUntil(t, s, "PID:")
	for !regexp.MustCompile(`PID:[0-9]+`).MatchString(out) {
		out += readUntil(t, s, "\r\n")
	}
	pid := regexp.MustCompile(`PID:([0-9]+)`).FindStringSubmatch(out)[1]
	s.Close()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		_, err := os.Stat("/proc/" + pid)
		if os.IsNotExist(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat("/proc/" + pid); !os.IsNotExist(err) {
		t.Fatal("disconnected shell survived")
	}
	var reopened Session
	for end := time.Now().Add(time.Second); time.Now().Before(end); {
		var err error
		reopened, err = Dial(context.Background(), path, Size{80, 24})
		if err == nil {
			reopened.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("disconnected session retained the terminal lease")
}

func TestUnrelatedPeerCannotStartTerminal(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is authorized for recovery")
	}
	o := ownOptions()
	o.AllowedUID++
	path := brokerFixture(t, o)
	if s, err := Dial(context.Background(), path, Size{80, 24}); err == nil {
		s.Close()
		t.Fatal("unrelated UID received a shell")
	}
}

func TestInvalidAndOversizedFramesDoNotReserveShell(t *testing.T) {
	path := brokerFixture(t, ownOptions())
	for _, frame := range []string{`{"type":"start","columns":80,"rows":24,"command":"unsafe"}` + "\n", `{"type":"start","columns":0,"rows":24}` + "\n", strings.Repeat("x", 9000) + "\n"} {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(time.Second))
		io.WriteString(conn, frame)
		buffer := make([]byte, 1024)
		n, _ := conn.Read(buffer)
		conn.Close()
		if !strings.Contains(string(buffer[:n]), "error") {
			t.Fatal("invalid frame was not rejected")
		}
	}
	openFixture(t, path)
}

func TestIdleTerminalClosesAutomatically(t *testing.T) {
	o := ownOptions()
	o.IdleTimeout = 60 * time.Millisecond
	path := brokerFixture(t, o)
	s := openFixture(t, path)
	done := make(chan error, 1)
	go func() {
		for {
			_, err := s.Read()
			if err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("idle shell remained open")
	}
}

func TestTerminalSizeAndInputBounds(t *testing.T) {
	path := brokerFixture(t, ownOptions())
	s := openFixture(t, path)
	for _, size := range []Size{{0, 24}, {19, 24}, {241, 24}, {80, 4}, {80, 121}} {
		if s.Resize(size) == nil {
			t.Fatal("invalid terminal geometry accepted")
		}
	}
	if s.Write(make([]byte, 4097)) == nil {
		t.Fatal("oversized terminal input accepted")
	}
}
