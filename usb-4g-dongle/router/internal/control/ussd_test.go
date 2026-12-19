package control

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"homelab/ufi-router/internal/platform"
)

type allowanceCommand struct {
	program string
	args    []string
	output  []byte
	err     error
}
type allowanceRunner struct {
	t       *testing.T
	steps   []allowanceCommand
	calls   int
	timeout time.Duration
}

func (r *allowanceRunner) Run(ctx context.Context, program string, args ...string) ([]byte, error) {
	r.t.Helper()
	if r.calls >= len(r.steps) {
		r.t.Errorf("unexpected command: %s %q", program, args)
		return nil, errors.New("unexpected_command")
	}
	step := r.steps[r.calls]
	r.calls++
	if program != step.program || !reflect.DeepEqual(args, step.args) {
		r.t.Errorf("command = %s %q, want %s %q", program, args, step.program, step.args)
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < r.timeout-time.Second || time.Until(deadline) > r.timeout {
		r.t.Errorf("wrong execution deadline for %q", args)
	}
	return step.output, step.err
}
func allowanceStatus(output string) allowanceCommand {
	return allowanceCommand{program: "/usr/bin/mmcli", args: []string{"-m", "any", "--3gpp-ussd-status", "--output-json"}, output: []byte(output)}
}
func allowanceInitiate(output []byte, err error) allowanceCommand {
	return allowanceCommand{program: "/usr/bin/mmcli", args: []string{"-m", allowanceModemPath, "--3gpp-ussd-initiate=*090*5#", "--timeout=120"}, output: output, err: err}
}

const idleAllowance = `{"modem":{"3gpp":{"ussd":{"network-notification":"--","network-request":"--","status":"idle"}},"dbus-path":"/org/freedesktop/ModemManager1/Modem/0"}}`
const allowanceModemPath = "/org/freedesktop/ModemManager1/Modem/0"

func allowanceModemStatus(output string) allowanceCommand {
	cmd := allowanceStatus(output)
	cmd.args[1] = allowanceModemPath
	return cmd
}

func TestAllowanceFinishesOnlyTheMenuLeftByItsOwnNumericReply(t *testing.T) {
	const reply = "Goi quy khach dang su dung:TEST:3200 MB;0.Quaylai"
	menu := strings.Replace(idleAllowance, `"idle"`, `"user-response"`, 1)
	for _, tc := range []struct {
		name      string
		after     string
		cancel    bool
		cancelErr error
	}{
		{"open balance menu", menu, true, nil},
		{"cancel error retains the reading", menu, true, errors.New("command_failed")},
		{"empty request", strings.Replace(menu, `"network-request":"--"`, `"network-request":""`, 1), true, nil},
		{"already idle", idleAllowance, false, nil},
		{"waiting for network", strings.Replace(menu, "user-response", "active", 1), false, nil},
		{"another menu", strings.Replace(menu, `"network-request":"--"`, `"network-request":"Enter a choice"`, 1), false, nil},
		{"missing request field", strings.Replace(menu, `"network-request":"--",`, "", 1), false, nil},
		{"different modem", strings.Replace(menu, "Modem/0", "Modem/1", 1), false, nil},
		{"unreadable state", "{", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := allowanceInitiate([]byte("USSD session initiated; new reply from network: '"+reply+"'"), nil)
			steps := []allowanceCommand{allowanceStatus(idleAllowance), start, allowanceModemStatus(tc.after)}
			if tc.cancel {
				steps = append(steps, allowanceCommand{program: "/usr/bin/mmcli", args: []string{"-m", allowanceModemPath, "--3gpp-ussd-cancel", "--timeout=10"}, err: tc.cancelErr})
			}
			op := runAllowance(t, steps)
			if op.State != "completed" || op.Result != reply {
				t.Fatalf("lost confirmed reading: %+v", op)
			}
		})
	}
}

func runAllowance(t *testing.T, steps []allowanceCommand) Operation {
	t.Helper()
	s, _, _, _, _ := newServiceFixture(t)
	runner := &allowanceRunner{t: t, steps: steps, timeout: 150 * time.Second}
	s.options.Runner = runner
	op, err := s.Submit(context.Background(), Action{Kind: "cellular_balance"})
	if err != nil {
		t.Fatalf("fixed allowance lookup rejected: %v", err)
	}
	finished := awaitOperation(t, s, op.ID)
	if runner.calls != len(steps) {
		t.Errorf("ran %d commands, want %d", runner.calls, len(steps))
	}
	return finished
}
func TestCellularAllowanceReturnsOnlyCarrierReply(t *testing.T) {
	reply := "Goi quy khach dang su dung:12SMT4G30:4095 MB;0.Quaylai"
	op := runAllowance(t, []allowanceCommand{allowanceStatus(idleAllowance), allowanceInitiate([]byte("USSD session initiated; new reply from network: '"+reply+"'\n"), nil), allowanceModemStatus(idleAllowance)})
	if op.State != "completed" || op.Result != reply || op.ErrorCode != "" {
		t.Fatalf("%+v", op)
	}
}
func TestAllowanceWithoutModemPathCanReadButCannotCancel(t *testing.T) {
	start := allowanceInitiate([]byte("USSD session initiated; new reply from network: '"+carrierAllowance+"'"), nil)
	start.args[1] = "any"
	before := strings.Replace(idleAllowance, allowanceModemPath, "", 1)
	op := runAllowance(t, []allowanceCommand{allowanceStatus(before), start})
	if op.State != "completed" || op.Result != carrierAllowance {
		t.Fatalf("lost confirmed balance: %+v", op)
	}
}
func TestCellularAllowanceRefusesBusyOrUnknownSession(t *testing.T) {
	for _, status := range []string{"active", "user-response", "unknown", ""} {
		t.Run(status, func(t *testing.T) {
			op := runAllowance(t, []allowanceCommand{allowanceStatus(`{"modem":{"3gpp":{"ussd":{"status":"` + status + `"}}}}`)})
			if op.State != "failed" || op.Result != "" {
				t.Fatalf("%+v", op)
			}
			if status == "active" || status == "user-response" {
				if op.ErrorCode != "cellular_balance_busy" {
					t.Fatalf("%+v", op)
				}
			}
		})
	}
}
func TestCellularAllowanceRejectsUncertainRepliesWithoutRetry(t *testing.T) {
	prefix := "USSD session initiated; new reply from network: '"
	for _, tc := range []struct {
		name   string
		output []byte
		err    error
	}{
		{"malformed", []byte("success"), nil}, {"missing-closing-quote", []byte(prefix + "4095 MB"), nil},
		{"empty", []byte(prefix + "'"), nil},
		{"prefix-only", []byte(prefix), nil}, {"oversized", []byte(prefix + strings.Repeat("é", 2049) + "'"), nil},
		{"non-utf8", append(append([]byte(prefix), 0xff), '\''), nil},
		{"truncated", []byte(prefix + "4095 MB'"), platform.ErrOutputTruncated},
		{"timeout", nil, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := runAllowance(t, []allowanceCommand{allowanceStatus(idleAllowance), allowanceInitiate(tc.output, tc.err)})
			if op.State != "failed" || op.Result != "" || op.ErrorCode != "cellular_balance_failed" {
				t.Fatalf("%+v", op)
			}
		})
	}
}
func TestCellularAllowancePreservesLiteralTextAtByteLimit(t *testing.T) {
	reply := "<b>It's available</b>\n" + strings.Repeat("é", 2036) + "OK"
	if len(reply) != 4096 {
		t.Fatalf("bad fixture size %d", len(reply))
	}
	op := runAllowance(t, []allowanceCommand{allowanceStatus(idleAllowance), allowanceInitiate([]byte("USSD session initiated; new reply from network: '"+reply+"'\n"), nil)})
	if op.State != "completed" || op.Result != reply {
		t.Fatalf("state=%s result bytes=%d", op.State, len(op.Result))
	}
}
func TestCellularAllowanceRejectsBadStatusWithoutInitiation(t *testing.T) {
	for _, step := range []allowanceCommand{allowanceStatus(`{`), allowanceStatus(`{}`), allowanceStatus(`{"modem":{"3gpp":{"ussd":{"status":true}}}}`), {program: "/usr/bin/mmcli", args: []string{"-m", "any", "--3gpp-ussd-status", "--output-json"}, err: context.DeadlineExceeded}} {
		op := runAllowance(t, []allowanceCommand{step})
		if op.State != "failed" || op.Result != "" || op.ErrorCode != "cellular_balance_failed" {
			t.Fatalf("%+v", op)
		}
	}
}
func TestCellularAllowanceUsesExistingRecoveryAndInputGates(t *testing.T) {
	s, _, _, store, _ := newServiceFixture(t)
	for _, a := range []Action{{Kind: "cellular_balance", TransactionID: strings.Repeat("a", 32)}, {Kind: "cellular_balance", Config: &Config{}}} {
		if _, err := s.Submit(context.Background(), a); !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("unexpected action accepted: %v", err)
		}
	}
	store.Save(Pending{ID: strings.Repeat("a", 32)})
	if _, err := s.Submit(context.Background(), Action{Kind: "cellular_balance"}); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("recovery gate bypassed: %v", err)
	}
}
func TestOtherCellularControlsKeepSixtySecondDeadline(t *testing.T) {
	s, _, _, _, _ := newServiceFixture(t)
	r := &allowanceRunner{t: t, timeout: 60 * time.Second, steps: []allowanceCommand{
		{program: "/usr/bin/nmcli", args: []string{"connection", "modify", "id", "ufi-cellular", "connection.autoconnect", "yes"}},
		{program: "/usr/bin/nmcli", args: []string{"-g", "connection.id,connection.autoconnect", "connection", "show", "id", "ufi-cellular"}, output: []byte("ufi-cellular\nyes\n")},
		{program: "/usr/bin/nmcli", args: []string{"-t", "-f", "NAME", "connection", "show", "--active"}, output: []byte("ufi-cellular\n")},
	}}
	s.options.Runner = r
	op, err := s.Submit(context.Background(), Action{Kind: "cellular_connect"})
	if err != nil {
		t.Fatal(err)
	}
	if finished := awaitOperation(t, s, op.ID); finished.State != "completed" {
		t.Fatalf("%+v", finished)
	}
}
