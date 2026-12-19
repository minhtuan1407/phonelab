package bootroot

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// WatchTrial is started only by newly activated native early init. A restart
// callback is reached only after the verified fallback is durable on disk.
func WatchTrial(ctx context.Context, l Layout, duration time.Duration, restart func() error) error {
	if duration <= 0 || duration > 180*time.Second {
		return errors.New("invalid trial duration")
	}
	deadline := time.NewTimer(duration)
	defer deadline.Stop()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		r, e := ReadRecord(l)
		if e == nil && (r.Phase == "confirmed" || r.Phase == "rolled_back") {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		case <-deadline.C:
			if e := RecoverTrial(l); e != nil {
				return e
			}
			syscall.Sync()
			return restart()
		}
	}
}

// Only native PID1 may recover a failed root transition after an already
// confirmed boot. A stale watchdog can never revoke host confirmation.
func RestoreBootFailureAndRestart(l Layout, restart func() error) error {
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		return errors.New("boot-failure recovery requires root PID1")
	}
	if e := recoverTrial(l, true); e != nil {
		return e
	}
	syscall.Sync()
	return restart()
}
