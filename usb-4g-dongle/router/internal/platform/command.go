package platform

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

var ErrOutputTruncated = errors.New("command_output_truncated")

type boundedOutput struct {
	data      []byte
	limit     int
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	available := b.limit - len(b.data)
	if len(p) > available {
		b.truncated = true
		p = p[:available]
	}
	b.data = append(b.data, p...)
	return n, nil
}

type ExecRunner struct {
	allowed  map[string]bool
	extraEnv []string
}

func NewExecRunner() *ExecRunner {
	return &ExecRunner{allowed: map[string]bool{
		"/usr/bin/nmcli": true, "/usr/bin/mmcli": true, "/usr/sbin/iw": true,
		"/usr/bin/journalctl": true, "/usr/bin/systemd-run": true, "/usr/bin/systemctl": true,
		"/sbin/logread": true, "/sbin/rc-service": true,
	}}
}

// Programs are fixed here; operation adapters additionally own all arguments.
// Submitted credentials are written to private files, never command arguments.
func (r *ExecRunner) Run(ctx context.Context, program string, args ...string) ([]byte, error) {
	if !r.allowed[program] {
		return nil, errors.New("unreviewed_executable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.WaitDelay = time.Second
	cmd.Env = append([]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8"}, r.extraEnv...)
	out := &boundedOutput{limit: 65536}
	stderr := &boundedOutput{limit: 4096}
	cmd.Stdout = out
	cmd.Stderr = stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errors.New("command_failed")
	}
	if out.truncated {
		return out.data, ErrOutputTruncated
	}
	return out.data, nil
}
