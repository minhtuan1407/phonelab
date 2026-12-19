package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const wifiFile = "ufi-hotspot.nmconnection"
const cellFile = "ufi-cellular.nmconnection"
const wifiID = "ufi-hotspot"
const cellID = "ufi-cellular"

type Commander interface {
	Run(context.Context, string, ...string) ([]byte, error)
}
type NetworkBackend struct {
	dir     string
	runner  Commander
	dnsRoot string
}

func NewNetworkBackend(dir string, runner Commander) *NetworkBackend {
	return &NetworkBackend{dir: dir, runner: runner, dnsRoot: "/"}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
var byteSSID = regexp.MustCompile(`^(?:[0-9]{1,3};)+$`)

type keyFile map[string]map[string]string

func unescapeKey(s string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			out.WriteByte(s[i])
			continue
		}
		i++
		if i == len(s) {
			return "", errors.New("invalid_profile_escape")
		}
		switch s[i] {
		case '\\':
			out.WriteByte('\\')
		case 's':
			out.WriteByte(' ')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		default:
			return "", errors.New("invalid_profile_escape")
		}
	}
	return out.String(), nil
}

func parseKeyFile(data []byte) (keyFile, error) {
	if len(data) > 16384 || !utf8.Valid(data) {
		return nil, errors.New("invalid_profile")
	}
	result := keyFile{}
	group := ""
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			group = trimmed[1 : len(trimmed)-1]
			if group == "wifi" {
				group = "802-11-wireless"
			}
			if group == "wifi-security" {
				group = "802-11-wireless-security"
			}
			if result[group] == nil {
				result[group] = map[string]string{}
			}
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 || group == "" {
			return nil, errors.New("invalid_profile")
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimLeft(parts[1], " \t")
		if _, exists := result[group][key]; exists {
			return nil, errors.New("duplicate_profile_property")
		}
		decoded, err := unescapeKey(value)
		if err != nil {
			return nil, err
		}
		result[group][key] = decoded
	}
	return result, nil
}

func profileConfig(profiles map[string][]byte) (Config, keyFile, keyFile, error) {
	var c Config
	w, err := parseKeyFile(profiles[wifiFile])
	if err != nil {
		return c, nil, nil, err
	}
	g, err := parseKeyFile(profiles[cellFile])
	if err != nil {
		return c, nil, nil, err
	}
	if w["connection"]["id"] != wifiID || g["connection"]["id"] != cellID || !uuidPattern.MatchString(w["connection"]["uuid"]) || !uuidPattern.MatchString(g["connection"]["uuid"]) {
		return c, nil, nil, errors.New("unrecognized_owned_profile")
	}
	ssid := w["802-11-wireless"]["ssid"]
	if byteSSID.MatchString(ssid) {
		var data []byte
		for _, s := range strings.Split(strings.TrimSuffix(ssid, ";"), ";") {
			v, e := strconv.Atoi(s)
			if e != nil || v > 255 {
				return c, nil, nil, errors.New("invalid_ssid_bytes")
			}
			data = append(data, byte(v))
		}
		ssid = string(data)
	}
	channel, err := strconv.Atoi(w["802-11-wireless"]["channel"])
	if err != nil {
		return c, nil, nil, errors.New("invalid_profile_channel")
	}
	c = Config{Version: 1, WiFi: WiFi{SSID: ssid, Password: w["802-11-wireless-security"]["psk"], Channel: channel}, Cellular: Cellular{APN: g["gsm"]["apn"], Username: g["gsm"]["username"], Password: g["gsm"]["password"], AutoConfig: g["gsm"]["auto-config"] == "true", AutoConnect: g["connection"]["autoconnect"] != "false"}}
	c.WiFi.DNS, err = hotspotDNSPolicy(w)
	if err != nil {
		return c, nil, nil, err
	}
	if c.WiFiClient, err = clientProfileConfig(profiles, w); err != nil {
		return c, nil, nil, err
	}
	if err = c.Validate(); err != nil || c.WiFi.Password == "" {
		return c, nil, nil, errors.New("unsupported_owned_profile")
	}
	return c, w, g, nil
}

func (b *NetworkBackend) Snapshot(ctx context.Context) (Checkpoint, error) {
	profiles := map[string][]byte{}
	for _, name := range []string{wifiFile, cellFile, clientFile} {
		path := filepath.Join(b.dir, name)
		info, err := os.Lstat(path)
		if name == clientFile && os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 {
			return Checkpoint{}, errors.New("owned_profile_unavailable")
		}
		f, err := os.Open(path)
		if err != nil {
			return Checkpoint{}, errors.New("owned_profile_unavailable")
		}
		data, err := io.ReadAll(io.LimitReader(f, 16385))
		f.Close()
		if err != nil || len(data) > 16384 {
			return Checkpoint{}, errors.New("owned_profile_unavailable")
		}
		profiles[name] = data
	}
	c, _, _, err := profileConfig(profiles)
	if err != nil {
		return Checkpoint{}, err
	}
	active, err := b.cellActive(ctx)
	if err != nil {
		return Checkpoint{}, err
	}
	return Checkpoint{Config: c, Profiles: profiles, CellularWasActive: active}, nil
}

func (b *NetworkBackend) cellActive(ctx context.Context) (bool, error) {
	data, err := b.run(ctx, "/usr/bin/nmcli", "-t", "-f", "NAME", "connection", "show", "--active")
	if err != nil {
		return false, err
	}
	for _, name := range strings.Split(string(data), "\n") {
		if name == cellID {
			return true, nil
		}
	}
	return false, nil
}

func escapeKey(s string) string {
	return strings.NewReplacer("\\", "\\\\", " ", "\\s", "\n", "\\n", "\r", "\\r", "\t", "\\t").Replace(s)
}
func renderWiFi(c Config, uuid string) []byte {
	var ssid strings.Builder
	for _, v := range []byte(c.WiFi.SSID) {
		fmt.Fprintf(&ssid, "%d;", v)
	}
	return []byte(fmt.Sprintf("[connection]\nid=%s\nuuid=%s\ntype=wifi\ninterface-name=wlan0\nautoconnect=%t\n\n[wifi]\nssid=%s\nmode=ap\nband=bg\nchannel=%d\n\n[wifi-security]\nkey-mgmt=wpa-psk\npsk=%s\npsk-flags=0\nproto=rsn;\npairwise=ccmp;\ngroup=ccmp;\npmf=1\n\n[ipv4]\nmethod=shared\naddress1=192.168.72.1/24\n\n[ipv6]\nmethod=disabled\n", wifiID, uuid, !c.WiFiClient.Enabled, ssid.String(), c.WiFi.Channel, escapeKey(c.WiFi.Password)))
}

func renderCell(c Config, uuid string) []byte {
	g := c.Cellular
	var optional strings.Builder
	for _, field := range []struct{ name, value string }{{"apn", g.APN}, {"username", g.Username}, {"password", g.Password}} {
		if field.value != "" {
			fmt.Fprintf(&optional, "%s=%s\n", field.name, escapeKey(field.value))
		}
	}
	return []byte(fmt.Sprintf("[connection]\nid=%s\nuuid=%s\ntype=gsm\nautoconnect=%t\n\n[gsm]\nauto-config=%t\n%spassword-flags=0\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=disabled\n", cellID, uuid, g.AutoConnect, g.AutoConfig, optional.String()))
}

func (b *NetworkBackend) run(ctx context.Context, program string, args ...string) ([]byte, error) {
	data, err := b.runner.Run(ctx, program, args...)
	if err != nil {
		return nil, errors.New("network_controller_rejected")
	}
	return data, nil
}

func (b *NetworkBackend) Apply(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.WiFi.Password == "" || c.Cellular.ClearPassword {
		return errors.New("unresolved_credentials")
	}
	old, err := b.Snapshot(ctx)
	if err != nil {
		return err
	}
	if !slices.Equal(old.Config.WiFi.DNS, c.WiFi.DNS) {
		return errors.New("hotspot_dns_requires_restart")
	}
	if old.Config.WiFiClient != c.WiFiClient {
		return errors.New("wifi_client_requires_restart")
	}
	_, w, g, err := profileConfig(old.Profiles)
	if err != nil {
		return err
	}
	var files []string
	if !old.Config.WiFi.Equal(c.WiFi) {
		path := filepath.Join(b.dir, wifiFile)
		if err = WritePrivate(path, renderWiFiMetadata(c, w)); err != nil {
			return errors.New("profile_write_failed")
		}
		files = append(files, path)
	}
	if old.Config.Cellular != c.Cellular {
		path := filepath.Join(b.dir, cellFile)
		if err = WritePrivate(path, renderCell(c, g["connection"]["uuid"])); err != nil {
			return errors.New("profile_write_failed")
		}
		files = append(files, path)
	}
	if len(files) == 0 {
		return nil
	}
	if _, err = b.run(ctx, "/usr/bin/nmcli", append([]string{"connection", "load"}, files...)...); err != nil {
		return err
	}
	if !old.Config.WiFi.Equal(c.WiFi) {
		_, err = b.run(ctx, "/usr/bin/nmcli", "-w", "45", "connection", "up", wifiID)
	}
	return err
}

func cliValues(data []byte, count int) ([]string, error) {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != count {
		return nil, errors.New("unexpected_controller_readback")
	}
	for n, line := range lines {
		var value strings.Builder
		for i := 0; i < len(line); i++ {
			if line[i] == '\\' {
				i++
				if i == len(line) || line[i] != '\\' && line[i] != ':' {
					return nil, errors.New("invalid_controller_escape")
				}
			}
			value.WriteByte(line[i])
		}
		lines[n] = value.String()
	}
	return lines, nil
}

func (b *NetworkBackend) Verify(ctx context.Context, c Config) error {
	stored, err := b.Snapshot(ctx)
	if err != nil || !stored.Config.Equal(c) {
		return errors.New("stored_config_mismatch")
	}
	data, err := b.run(ctx, "/usr/bin/nmcli", "--show-secrets", "-g", "802-11-wireless.ssid,802-11-wireless.channel,802-11-wireless-security.psk", "connection", "show", wifiID)
	if err != nil {
		return err
	}
	w, err := cliValues(data, 3)
	if err != nil || w[0] != c.WiFi.SSID || w[1] != strconv.Itoa(c.WiFi.Channel) || w[2] != c.WiFi.Password {
		return errors.New("wifi_controller_mismatch")
	}
	data, err = b.run(ctx, "/usr/bin/nmcli", "--show-secrets", "-g", "gsm.auto-config,gsm.apn,gsm.username,gsm.password,connection.autoconnect", "connection", "show", cellID)
	if err != nil {
		return err
	}
	g, err := cliValues(data, 5)
	if err != nil {
		return err
	}
	if g[0] != "yes" && g[0] != "no" || g[4] != "yes" && g[4] != "no" {
		return errors.New("unknown_cellular_controller_value")
	}
	if (g[0] == "yes") != c.Cellular.AutoConfig || g[1] != c.Cellular.APN || g[2] != c.Cellular.Username || g[3] != c.Cellular.Password || (g[4] == "yes") != c.Cellular.AutoConnect {
		return errors.New("cellular_controller_mismatch")
	}
	data, err = b.run(ctx, "/usr/bin/nmcli", "-g", "GENERAL.STATE,GENERAL.CONNECTION", "device", "show", "wlan0")
	if err != nil {
		return err
	}
	state, err := cliValues(data, 2)
	if err != nil || !strings.HasPrefix(state[0], "100 ") || state[1] != selectedWiFiID(c) {
		return errors.New("wifi_not_active")
	}
	data, err = b.run(ctx, "/usr/sbin/iw", "dev", "wlan0", "info")
	if err != nil {
		return err
	}
	ssid, mode := "", ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimLeft(line, " \t")
		if strings.HasPrefix(line, "ssid ") {
			ssid = strings.TrimPrefix(line, "ssid ")
		}
		if strings.HasPrefix(line, "type ") {
			mode = strings.TrimPrefix(line, "type ")
		}
	}
	wantSSID, wantMode := c.WiFi.SSID, "AP"
	if c.WiFiClient.Enabled {
		wantSSID, wantMode = c.WiFiClient.SSID, "managed"
	}
	if mode != wantMode || ssid != wantSSID {
		return errors.New("wifi_radio_mismatch")
	}
	if c.WiFiClient.Enabled {
		return b.verifyClient(ctx, c)
	}
	return nil
}

func (b *NetworkBackend) Restore(ctx context.Context, old Checkpoint) error {
	if err := b.RestoreSaved(ctx, old); err != nil {
		return err
	}
	files := []string{"connection", "load", filepath.Join(b.dir, wifiFile), filepath.Join(b.dir, cellFile)}
	if old.Profiles[clientFile] != nil {
		files = append(files, filepath.Join(b.dir, clientFile))
	}
	if _, err := b.run(ctx, "/usr/bin/nmcli", files...); err != nil {
		return err
	}
	// Cellular-only recovery must not stop or reactivate the Wi-Fi radio.
	// A legacy Wi-Fi transaction is recovered by the manager's cold path.
	// Restoring an offline profile must also stop data newly activated by a
	// rejected autoconnect change. Existing manual data sessions are retained.
	if !old.CellularWasActive {
		active, e := b.cellActive(ctx)
		if e != nil {
			return e
		}
		if active {
			if _, e = b.run(ctx, "/usr/bin/nmcli", "-w", "20", "connection", "down", cellID); e != nil {
				return e
			}
		}
	}
	return b.Verify(ctx, old.Config)
}
