package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type HostServices struct {
	root, id string
	runner   StatusRunner
}

func NewHostServices(root string, runner StatusRunner) *HostServices {
	s := &HostServices{root: root, runner: runner}
	for _, name := range []string{"etc/os-release", "usr/lib/os-release"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || len(data) > 8192 {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "ID=") {
				s.id = strings.Trim(strings.TrimPrefix(line, "ID="), "\"'")
			}
		}
		break
	}
	return s
}

func (s *HostServices) ReadLogs(ctx context.Context) ([]byte, error) {
	switch s.id {
	case "debian":
		return s.runner.Run(ctx, "/usr/bin/journalctl", "-n", "100", "-r", "--no-pager", "-o", "short-iso", "-u", "NetworkManager.service", "-u", "ModemManager.service", "-u", "ufi-router-helper.service", "-u", "ufi-router-web.service")
	case "alpine":
		data, err := s.runner.Run(ctx, "/sbin/logread")
		// A truncated ring may omit recent records. Refuse it instead of inventing recency.
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		out := make([]string, 0, 100)
		for i := len(lines) - 1; i >= 0 && len(out) < 100; i-- {
			for _, name := range []string{"NetworkManager[", "ModemManager[", "ufi-router-helper[", "ufi-router-web[", "ufi-router-leds[", "ufi-router-helper:", "ufi-router-web:", "ufi-router-leds:"} {
				if strings.Contains(lines[i], name) {
					out = append(out, lines[i])
					break
				}
			}
		}
		return []byte(strings.Join(out, "\n")), nil
	default:
		return nil, errors.New("unsupported_host_services")
	}
}

func (s *HostServices) ScheduleReboot(ctx context.Context) error {
	var err error
	switch s.id {
	case "debian":
		_, err = s.runner.Run(ctx, "/usr/bin/systemd-run", "--collect", "--unit=ufi-router-reboot", "--on-active=3", "/usr/bin/systemctl", "reboot")
	case "alpine":
		_, err = s.runner.Run(ctx, "/sbin/rc-service", "ufi-router-reboot", "start")
	default:
		err = errors.New("unsupported_host_services")
	}
	return err
}

// Modes is zero: this queries kernel discipline state without changing the clock.
func (s *HostServices) ClockSynced() bool {
	if s.root != "/" {
		return false
	}
	var tx syscall.Timex
	state, err := syscall.Adjtimex(&tx)
	return clockSynchronized(state, tx.Status, err)
}

func clockSynchronized(state int, status int32, err error) bool {
	return err == nil && state >= 0 && state != 5 && status&(0x40|0x1000) == 0
}
