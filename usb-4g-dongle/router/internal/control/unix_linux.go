package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Reply size includes the complete JSON envelope, excluding its final newline.
// A collector has three independent 64 KiB command reports that can each grow
// sixfold under JSON escaping, plus bounded system files, 64 clients, 120
// metrics and either 400 allowance rows/latest text or 32 operation replies.
// Two MiB covers both forms without dropping any published status fields.
const maxControlReplyBytes = 2 * 1024 * 1024

type unixRequest struct {
	Method string  `json:"method"`
	Action *Action `json:"action,omitempty"`
}
type unixReply struct {
	Error     string        `json:"error,omitempty"`
	Status    *RouterStatus `json:"status,omitempty"`
	Settings  *Config       `json:"settings,omitempty"`
	Operation *Operation    `json:"operation,omitempty"`
	Logs      *LogReport    `json:"logs,omitempty"`
}

func readFrame(conn net.Conn, maximum int, target any) error {
	frame, err := bufio.NewReader(io.LimitReader(conn, int64(maximum+1))).ReadBytes('\n')
	if err != nil || len(frame) > maximum || !utf8.Valid(frame) {
		return errors.New("invalid_control_frame")
	}
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid_control_frame")
	}
	return nil
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var credentialError error
	if err = raw.Control(func(fd uintptr) {
		credentials, e := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		credentialError = e
		if e == nil {
			uid = credentials.Uid
		}
	}); err != nil {
		return 0, err
	}
	return uid, credentialError
}

func publicError(err error) string {
	if errors.Is(err, ErrCheckChanged) {
		return "connection_check_changed"
	}
	if errors.Is(err, ErrTelnyxUnavailable) {
		return "telnyx_unavailable"
	}
	if errors.Is(err, ErrBusy) {
		return "control_busy"
	}
	if errors.Is(err, ErrRecoveryRequired) {
		return "settings_recovery_required"
	}
	if errors.Is(err, ErrInvalidAction) {
		return "invalid_action"
	}
	return "control_unavailable"
}

func ServeUnix(ctx context.Context, path string, allowedUID uint32, controller Controller) error {
	if info, err := os.Lstat(path); err == nil {
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uint32(os.Geteuid()) || info.Mode()&os.ModeSocket == 0 {
			return errors.New("unsafe_control_socket_path")
		}
		if existing, e := net.DialTimeout("unix", path, 100*time.Millisecond); e == nil {
			existing.Close()
			return errors.New("control_service_already_running")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	if err = os.Chmod(path, 0660); err != nil {
		listener.Close()
		return err
	}
	defer listener.Close()
	defer os.Remove(path)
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
	slots := make(chan struct{}, 8)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			uid, e := peerUID(conn)
			if e != nil || uid != 0 && uid != allowedUID {
				json.NewEncoder(conn).Encode(unixReply{Error: "control_access_denied"})
				return
			}
			var request unixRequest
			if readFrame(conn, 16384, &request) != nil {
				json.NewEncoder(conn).Encode(unixReply{Error: "invalid_request"})
				return
			}
			callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			var reply unixReply
			if request.Method != "submit" && request.Action != nil {
				reply.Error = "invalid_request"
			} else {
				switch request.Method {
				case "status":
					value, err := controller.Status(callCtx)
					if err != nil {
						reply.Error = publicError(err)
					} else {
						reply.Status = &value
					}
				case "settings":
					value, err := controller.Settings(callCtx)
					if err != nil {
						reply.Error = publicError(err)
					} else {
						value = value.Public()
						reply.Settings = &value
					}
				case "logs":
					value, err := controller.Logs(callCtx)
					if err != nil {
						reply.Error = publicError(err)
					} else {
						reply.Logs = &value
					}
				case "submit":
					if request.Action == nil {
						reply.Error = "invalid_action"
					} else {
						value, err := controller.Submit(callCtx, *request.Action)
						if err != nil {
							reply.Error = publicError(err)
						} else {
							reply.Operation = &value
						}
					}
				default:
					reply.Error = "invalid_request"
				}
			}
			data, err := json.Marshal(reply)
			if err != nil || len(data) > maxControlReplyBytes {
				data = []byte(`{"error":"control_response_unavailable"}`)
			}
			conn.Write(append(data, '\n'))
		}()
	}
}

type UnixController struct{ Socket string }

func NewUnixController(socket string) *UnixController { return &UnixController{Socket: socket} }
func (c *UnixController) call(ctx context.Context, request unixRequest) (unixReply, error) {
	var reply unixReply
	deadline := time.Now().Add(4 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return reply, errors.New("control_unavailable")
	}
	defer conn.Close()
	conn.SetDeadline(deadline)
	data, err := json.Marshal(request)
	if err != nil || len(data) > 16383 {
		return reply, ErrInvalidAction
	}
	if _, err = conn.Write(append(data, '\n')); err != nil {
		return reply, errors.New("control_unavailable")
	}
	if readFrame(conn, maxControlReplyBytes+1, &reply) != nil {
		return reply, errors.New("control_unavailable")
	}
	if reply.Error != "" {
		switch reply.Error {
		case "connection_check_changed":
			return reply, ErrCheckChanged
		case "telnyx_unavailable":
			return reply, ErrTelnyxUnavailable
		case "control_busy":
			return reply, ErrBusy
		case "settings_recovery_required":
			return reply, ErrRecoveryRequired
		case "invalid_action":
			return reply, ErrInvalidAction
		default:
			return reply, errors.New("control_unavailable")
		}
	}
	return reply, nil
}
func (c *UnixController) Status(ctx context.Context) (RouterStatus, error) {
	reply, err := c.call(ctx, unixRequest{Method: "status"})
	if err != nil {
		return RouterStatus{}, err
	}
	if reply.Status == nil {
		return RouterStatus{}, errors.New("invalid_control_response")
	}
	return *reply.Status, nil
}
func (c *UnixController) Settings(ctx context.Context) (Config, error) {
	reply, err := c.call(ctx, unixRequest{Method: "settings"})
	if err != nil {
		return Config{}, err
	}
	if reply.Settings == nil {
		return Config{}, errors.New("invalid_control_response")
	}
	return reply.Settings.Public(), nil
}
func (c *UnixController) Submit(ctx context.Context, a Action) (Operation, error) {
	reply, err := c.call(ctx, unixRequest{Method: "submit", Action: &a})
	if err != nil {
		return Operation{}, err
	}
	if reply.Operation == nil {
		return Operation{}, errors.New("invalid_control_response")
	}
	return *reply.Operation, nil
}
func (c *UnixController) Logs(ctx context.Context) (LogReport, error) {
	reply, err := c.call(ctx, unixRequest{Method: "logs"})
	if err != nil {
		return LogReport{}, err
	}
	if reply.Logs == nil {
		return LogReport{}, errors.New("invalid_control_response")
	}
	return *reply.Logs, nil
}
