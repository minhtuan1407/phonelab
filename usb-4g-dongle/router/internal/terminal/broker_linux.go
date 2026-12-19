package terminal

import (
	"context"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

type Options struct {
	AllowedUID  uint32
	GroupID     int
	IdleTimeout time.Duration
	MaxDuration time.Duration
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var credentialError error
	err = raw.Control(func(fd uintptr) {
		cred, e := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		credentialError = e
		if e == nil {
			uid = cred.Uid
		}
	})
	if err != nil {
		return 0, err
	}
	return uid, credentialError
}

func Serve(ctx context.Context, path string, options Options) error {
	if options.IdleTimeout <= 0 {
		options.IdleTimeout = 10 * time.Minute
	}
	if options.MaxDuration <= 0 {
		options.MaxDuration = time.Hour
	}
	if info, err := os.Lstat(path); err == nil {
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uint32(os.Geteuid()) || info.Mode()&os.ModeSocket == 0 {
			return ErrUnavailable
		}
		if conn, e := net.DialTimeout("unix", path, 100*time.Millisecond); e == nil {
			conn.Close()
			return ErrBusy
		}
		if os.Remove(path) != nil {
			return ErrUnavailable
		}
	} else if !os.IsNotExist(err) {
		return ErrUnavailable
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return ErrUnavailable
	}
	defer listener.Close()
	defer os.Remove(path)
	if os.Chown(path, -1, options.GroupID) != nil || os.Chmod(path, 0660) != nil {
		return ErrUnavailable
	}
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			listener.Close()
		case <-stopped:
		}
	}()
	var workers sync.WaitGroup
	defer workers.Wait()
	handshakes := make(chan struct{}, 8)
	active := make(chan struct{}, 1)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return ErrUnavailable
		}
		select {
		case handshakes <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-handshakes }()
			defer conn.Close()
			conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			w := newWire(conn)
			uid, e := peerUID(conn)
			if e != nil || uid != 0 && uid != options.AllowedUID {
				w.write(frame{Type: "error", Code: "terminal_access_denied"})
				return
			}
			f, e := w.read()
			if e != nil || f.Type != "start" || !f.dimensionsOnly() {
				w.write(frame{Type: "error", Code: "invalid_terminal_message"})
				return
			}
			select {
			case active <- struct{}{}:
				defer func() { <-active }()
			default:
				w.write(frame{Type: "error", Code: "terminal_busy"})
				return
			}
			conn.SetReadDeadline(time.Time{})
			runShell(ctx, w, f.size(), options)
		}()
	}
}

func runShell(ctx context.Context, w *wire, size Size, options Options) {
	cmd := exec.Command("/bin/sh", "-i")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "USER=root", "LOGNAME=root", "SHELL=/bin/sh", "TERM=xterm-256color", "LANG=C.UTF-8", "HISTFILE=/dev/null", "HISTSIZE=0"}
	file, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: size.Columns, Rows: size.Rows})
	if err != nil {
		w.write(frame{Type: "error", Code: "terminal_unavailable"})
		return
	}
	processDone := make(chan struct{})
	go func() { cmd.Wait(); close(processDone) }()
	defer func() { file.Close(); cmd.Process.Kill(); <-processDone }()
	if syscall.SetNonblock(int(file.Fd()), true) != nil || w.write(frame{Type: "ready"}) != nil {
		return
	}
	inputDone, outputDone := make(chan struct{}), make(chan struct{})
	var activityMu sync.Mutex
	lastInput := time.Now()
	go func() {
		defer close(inputDone)
		for {
			f, e := w.read()
			if e != nil {
				return
			}
			switch f.Type {
			case "input":
				if len(f.Data) == 0 || f.Columns != 0 || f.Rows != 0 || f.Code != "" {
					return
				}
				activityMu.Lock()
				lastInput = time.Now()
				activityMu.Unlock()
				if _, e = file.Write(f.Data); e != nil {
					return
				}
			case "resize":
				if !f.dimensionsOnly() || pty.Setsize(file, &pty.Winsize{Cols: f.Columns, Rows: f.Rows}) != nil {
					return
				}
			default:
				return
			}
		}
	}()
	go func() {
		defer close(outputDone)
		data := make([]byte, MaxChunk)
		for {
			n, e := file.Read(data)
			if n > 0 && w.write(frame{Type: "output", Data: data[:n]}) != nil {
				return
			}
			if e != nil {
				w.write(frame{Type: "exit"})
				return
			}
		}
	}()
	interval := min(time.Second, options.IdleTimeout/4, options.MaxDuration/4)
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	started := time.Now()
running:
	for {
		select {
		case <-ctx.Done():
			break running
		case <-inputDone:
			break running
		case <-outputDone:
			break running
		case <-processDone:
			select {
			case <-outputDone:
			case <-time.After(time.Second):
			}
			break running
		case <-ticker.C:
			activityMu.Lock()
			idle := time.Since(lastInput)
			activityMu.Unlock()
			if idle >= options.IdleTimeout || time.Since(started) >= options.MaxDuration {
				break running
			}
		}
	}
	// Closing the controlling PTY hangs up attached jobs. Explicitly detached
	// jobs retain the same semantics as an SSH session.
	w.conn.Close()
	file.Close()
	cmd.Process.Kill()
	<-inputDone
	<-outputDone
}
