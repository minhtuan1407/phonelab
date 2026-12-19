package platform

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Substitutes only the external process boundary, so a regression cannot reboot the host.
type serviceCall struct {
	program string
	args    []string
	output  []byte
	err     error
}

func (r *serviceCall) Run(_ context.Context, p string, a ...string) ([]byte, error) {
	r.program = p
	r.args = append([]string(nil), a...)
	return r.output, r.err
}

func TestAlpineLogsKeepNewestHundredRelevantEntries(t *testing.T) {
	root := t.TempDir()
	put(t, root, "etc/os-release", "ID=alpine\n")
	r := &serviceCall{}
	for i := 0; i < 110; i++ {
		r.output = append(r.output, fmt.Appendf(nil, "time daemon.info NetworkManager[%d]: event-%d\n", i, i)...)
	}
	r.output = append(r.output, []byte("time auth.info sshd[1]: unrelated\n")...)
	data, err := NewHostServices(root, r).ReadLogs(context.Background())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if err != nil || len(lines) != 100 || !strings.Contains(lines[0], "event-109") || !strings.Contains(lines[99], "event-10") || strings.Contains(string(data), "unrelated") {
		t.Fatalf("bounded reverse log selection: %q %v", data, err)
	}
	if r.program != "/sbin/logread" || len(r.args) != 0 {
		t.Fatal("logread invocation changed")
	}
}

func TestAlpineLogsIncludePhysicalStatusLightFaults(t *testing.T) {
	root := t.TempDir()
	put(t, root, "etc/os-release", "ID=alpine\n")
	r := &serviceCall{output: []byte("time user.notice ufi-router-leds: helper_unavailable\ntime user.error ufi-router-leds[42]: expected_binary_status_leds_unavailable\ntime auth.info sshd[1]: unrelated\n")}
	data, err := NewHostServices(root, r).ReadLogs(context.Background())
	if err != nil || !strings.Contains(string(data), "helper_unavailable") || !strings.Contains(string(data), "expected_binary_status_leds_unavailable") || strings.Contains(string(data), "unrelated") {
		t.Fatalf("LED fault details did not reach Logs: %q, %v", data, err)
	}
}

func TestDebianAndAlpineUseTheirFixedRebootQueues(t *testing.T) {
	for _, tc := range []struct {
		id, program string
		args        []string
	}{
		{"debian", "/usr/bin/systemd-run", []string{"--collect", "--unit=ufi-router-reboot", "--on-active=3", "/usr/bin/systemctl", "reboot"}},
		{"alpine", "/sbin/rc-service", []string{"ufi-router-reboot", "start"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "etc/os-release", "ID="+tc.id+"\n")
			r := &serviceCall{}
			if err := NewHostServices(root, r).ScheduleReboot(context.Background()); err != nil {
				t.Fatal(err)
			}
			if r.program != tc.program || !reflect.DeepEqual(r.args, tc.args) {
				t.Fatalf("wrong fixed queue: %s %v", r.program, r.args)
			}
		})
	}
}

func TestUnknownPlatformRefusesHostCommandsAndPropagatesFailure(t *testing.T) {
	root := t.TempDir()
	r := &serviceCall{}
	s := NewHostServices(root, r)
	if _, err := s.ReadLogs(context.Background()); err == nil {
		t.Fatal("unknown platform ran logs")
	}
	if s.ScheduleReboot(context.Background()) == nil || r.program != "" {
		t.Fatal("unknown platform ran command")
	}
	put(t, root, "etc/os-release", "ID=alpine\n")
	r.err = errors.New("failure")
	if NewHostServices(root, r).ScheduleReboot(context.Background()) == nil {
		t.Fatal("lost queue error")
	}
}

func TestClockDoesNotReportApproximateOrUnsynchronizedTimeAsSynced(t *testing.T) {
	for _, tc := range []struct {
		state  int
		status int32
		err    error
		want   bool
	}{
		{0, 0, nil, true}, {5, 0, nil, false}, {0, 0x40, nil, false}, {0, 0x1000, nil, false}, {0, 0, errors.New("query"), false},
	} {
		if clockSynchronized(tc.state, tc.status, tc.err) != tc.want {
			t.Fatalf("incorrect clock state %+v", tc)
		}
	}
}

func TestCollectorUsesStandardReleaseAndInjectedClock(t *testing.T) {
	c, root, _ := statusFixture(t)
	put(t, root, "etc/os-release", "ID=alpine\nPRETTY_NAME=\"Alpine Linux v3.24\"\n")
	c.ClockSynced = func() bool { return true }
	s := c.Collect(context.Background())
	if s.System.Distribution != "Alpine Linux v3.24" || !s.ClockSynced {
		t.Fatal("portable OS/clock observation missing")
	}
}
