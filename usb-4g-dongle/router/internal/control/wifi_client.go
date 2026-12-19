package control

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"homelab/ufi-router/internal/platform"
)

const clientFile = "ufi-client.nmconnection"
const clientID = "ufi-client"

func selectedWiFiID(c Config) string {
	if c.WiFiClient.Enabled {
		return clientID
	}
	return wifiID
}

func clientProfileConfig(profiles map[string][]byte, ap keyFile) (WiFiClient, error) {
	var c WiFiClient
	data, ok := profiles[clientFile]
	if !ok {
		if ap["connection"]["autoconnect"] == "false" {
			return c, errors.New("missing_wifi_client_profile")
		}
		return c, nil
	}
	w, err := parseKeyFile(data)
	if err != nil {
		return c, err
	}
	if w["connection"]["id"] != clientID || !uuidPattern.MatchString(w["connection"]["uuid"]) || w["connection"]["interface-name"] != "wlan0" || w["802-11-wireless"]["mode"] != "infrastructure" || w["ipv4"]["method"] != "auto" || w["802-11-wireless-security"]["key-mgmt"] != "wpa-psk" {
		return c, errors.New("unsupported_wifi_client_profile")
	}
	ssid := w["802-11-wireless"]["ssid"]
	if byteSSID.MatchString(ssid) {
		var decoded []byte
		for _, s := range strings.Split(strings.TrimSuffix(ssid, ";"), ";") {
			v, e := strconv.Atoi(s)
			if e != nil || v > 255 {
				return c, errors.New("invalid_ssid_bytes")
			}
			decoded = append(decoded, byte(v))
		}
		ssid = string(decoded)
	}
	c = WiFiClient{Enabled: w["connection"]["autoconnect"] == "true", SSID: ssid, Password: w["802-11-wireless-security"]["psk"]}
	if c.Password == "" || c.Enabled == (ap["connection"]["autoconnect"] != "false") {
		return c, errors.New("ambiguous_wifi_profiles")
	}
	return c, nil
}

func renderClient(c Config, uuid string) []byte {
	var ssid strings.Builder
	for _, v := range []byte(c.WiFiClient.SSID) {
		fmt.Fprintf(&ssid, "%d;", v)
	}
	return []byte(fmt.Sprintf("[connection]\nid=%s\nuuid=%s\ntype=wifi\ninterface-name=wlan0\nautoconnect=%t\n\n[wifi]\nssid=%s\nmode=infrastructure\nband=bg\n\n[wifi-security]\nkey-mgmt=wpa-psk\npsk=%s\npsk-flags=0\nproto=rsn;\npmf=1\n\n[ipv4]\nmethod=auto\ndhcp-hostname=ufi-router\n\n[ipv6]\nmethod=disabled\n", clientID, uuid, c.WiFiClient.Enabled, ssid.String(), escapeKey(c.WiFiClient.Password)))
}

// Stage writes only owned files. Do not load or activate these profiles on the
// running radio: stopping this device's Wi-Fi driver can crash the kernel.
func (b *NetworkBackend) Stage(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.WiFi.Password == "" || c.Cellular.ClearPassword || c.WiFiClient.SSID != "" && c.WiFiClient.Password == "" {
		return errors.New("unresolved_credentials")
	}
	old, err := b.Snapshot(ctx)
	if err != nil {
		return err
	}
	_, w, g, err := profileConfig(old.Profiles)
	if err != nil {
		return err
	}
	files := map[string][]byte{wifiFile: renderWiFiMetadata(c, w), cellFile: old.Profiles[cellFile]}
	if c.Cellular != old.Config.Cellular {
		files[cellFile] = renderCell(c, g["connection"]["uuid"])
	}
	if c.WiFiClient.SSID != "" {
		uuid := ""
		if data := old.Profiles[clientFile]; data != nil {
			key, e := parseKeyFile(data)
			if e != nil {
				return e
			}
			uuid = key["connection"]["uuid"]
		}
		if uuid == "" {
			var v [16]byte
			if _, err = rand.Read(v[:]); err != nil {
				return errors.New("profile_id_unavailable")
			}
			v[6] = v[6]&0x0f | 0x40
			v[8] = v[8]&0x3f | 0x80
			uuid = fmt.Sprintf("%x-%x-%x-%x-%x", v[:4], v[4:6], v[6:8], v[8:10], v[10:])
		}
		files[clientFile] = renderClient(c, uuid)
	}
	for _, name := range []string{wifiFile, cellFile, clientFile} {
		if err = ctx.Err(); err != nil {
			return err
		}
		if data := files[name]; data != nil {
			if err = WritePrivate(filepath.Join(b.dir, name), data); err != nil {
				return errors.New("profile_write_failed")
			}
		}
	}
	if files[clientFile] == nil {
		if err = os.Remove(filepath.Join(b.dir, clientFile)); err != nil && !os.IsNotExist(err) {
			return errors.New("profile_write_failed")
		}
		return syncDirectory(b.dir)
	}
	return nil
}

func (b *NetworkBackend) RestoreSaved(ctx context.Context, old Checkpoint) error {
	if len(old.Profiles) < 2 || len(old.Profiles) > 3 || old.Profiles[wifiFile] == nil || old.Profiles[cellFile] == nil {
		return errors.New("invalid_restore_profiles")
	}
	for name := range old.Profiles {
		if name != wifiFile && name != cellFile && name != clientFile {
			return errors.New("invalid_restore_profiles")
		}
	}
	c, _, _, err := profileConfig(old.Profiles)
	if err != nil || !c.Equal(old.Config) {
		return errors.New("invalid_restore_snapshot")
	}
	for _, name := range []string{wifiFile, cellFile, clientFile} {
		if err = ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(b.dir, name)
		if data := old.Profiles[name]; data != nil {
			if err = WritePrivate(path, data); err != nil {
				return errors.New("restore_write_failed")
			}
		} else if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
			return errors.New("restore_write_failed")
		}
	}
	return syncDirectory(b.dir)
}

func (b *NetworkBackend) BootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	id := strings.TrimSpace(string(data))
	if err != nil || !uuidPattern.MatchString(id) {
		return "", errors.New("boot_id_unavailable")
	}
	return id, nil
}

func (b *NetworkBackend) Restart(ctx context.Context) error {
	return platform.NewHostServices("/", b.runner).ScheduleReboot(ctx)
}

func (b *NetworkBackend) verifyClient(ctx context.Context, c Config) error {
	data, err := b.run(ctx, "/usr/bin/nmcli", "--show-secrets", "-g", "802-11-wireless.ssid,802-11-wireless-security.psk", "connection", "show", clientID)
	if err != nil {
		return err
	}
	values, err := cliValues(data, 2)
	if err != nil || values[0] != c.WiFiClient.SSID || values[1] != c.WiFiClient.Password {
		return errors.New("wifi_client_controller_mismatch")
	}
	data, err = b.run(ctx, "/usr/bin/nmcli", "-g", "IP4.ADDRESS", "device", "show", "wlan0")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		prefix, e := netip.ParsePrefix(line)
		if e == nil && prefix.Addr().Is4() && prefix.Addr().IsGlobalUnicast() && !prefix.Addr().IsLinkLocalUnicast() {
			return nil
		}
	}
	return errors.New("wifi_client_address_unavailable")
}
