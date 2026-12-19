package control

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

var errAllowanceBusy = errors.New("cellular_balance_busy")
var errAllowanceFailed = errors.New("cellular_balance_failed")
var ussdModemPath = regexp.MustCompile(`^/org/freedesktop/ModemManager1/Modem/[0-9]+$`)

type ussdSession struct {
	State          string  `json:"status"`
	NetworkRequest *string `json:"network-request"`
	modemPath      string
}

func (s *Service) readUSSDSession(ctx context.Context, modem string) (ussdSession, error) {
	data, err := s.options.Runner.Run(ctx, "/usr/bin/mmcli", "-m", modem, "--3gpp-ussd-status", "--output-json")
	var status struct {
		Modem struct {
			Path string `json:"dbus-path"`
			GPP  struct {
				USSD ussdSession `json:"ussd"`
			} `json:"3gpp"`
		} `json:"modem"`
	}
	if err != nil || !utf8.Valid(data) || json.Unmarshal(data, &status) != nil {
		return ussdSession{}, errAllowanceFailed
	}
	session := status.Modem.GPP.USSD
	session.modemPath = status.Modem.Path
	return session, nil
}

// Only this fixed, read-only lookup is exposed. A failed or ambiguous initiation
// is never retried or cancelled: it cannot prove ownership of a carrier session.
func (s *Service) cellularBalance(ctx context.Context) (string, error) {
	session, err := s.readUSSDSession(ctx, "any")
	if err != nil {
		return "", err
	}
	switch session.State {
	case "idle":
	case "active", "user-response":
		return "", errAllowanceBusy
	default:
		return "", errAllowanceFailed
	}
	modem := "any"
	if ussdModemPath.MatchString(session.modemPath) {
		modem = session.modemPath
	}
	data, err := s.options.Runner.Run(ctx, "/usr/bin/mmcli", "-m", modem, "--3gpp-ussd-initiate=*090*5#", "--timeout=120")
	if err != nil || !utf8.Valid(data) {
		return "", errAllowanceFailed
	}
	const prefix = "USSD session initiated; new reply from network: '"
	output := strings.TrimSpace(string(data))
	if len(output) <= len(prefix) || !strings.HasPrefix(output, prefix) || !strings.HasSuffix(output, "'") {
		return "", errAllowanceFailed
	}
	reply := output[len(prefix) : len(output)-1]
	if len(reply) == 0 || len(reply) > 4096 {
		return "", errAllowanceFailed
	}
	if _, _, known := parseAllowance(reply); known && modem != "any" {
		s.finishAllowanceMenu(ctx, modem)
	}
	return reply, nil
}

// MobiFone can leave its balance menu open after delivering the number.
// A separate network-initiated prompt belongs to the user. Cleanup never
// changes an already confirmed balance or sends a menu selection.
func (s *Service) finishAllowanceMenu(ctx context.Context, modem string) {
	menu, err := s.readUSSDSession(ctx, modem)
	if err != nil || menu.modemPath != modem || menu.State != "user-response" || menu.NetworkRequest == nil {
		return
	}
	if *menu.NetworkRequest == "" || *menu.NetworkRequest == "--" {
		_, _ = s.options.Runner.Run(ctx, "/usr/bin/mmcli", "-m", modem, "--3gpp-ussd-cancel", "--timeout=10")
	}
}
