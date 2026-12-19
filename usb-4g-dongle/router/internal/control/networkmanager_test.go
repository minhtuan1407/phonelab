package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const wifiFixture = "[connection]\nid=ufi-hotspot\nuuid=11111111-1111-4111-8111-111111111111\ntype=wifi\ninterface-name=wlan0\n[802-11-wireless]\nssid=UFI-Test\nmode=ap\nband=bg\nchannel=1\n[802-11-wireless-security]\nkey-mgmt=wpa-psk\npsk=fixture-wifi-secret\npmf=1\n[ipv4]\nmethod=shared\naddress1=192.168.4.1/24\n[ipv6]\nmethod=disabled\n"
const cellFixture = "[connection]\nid=ufi-cellular\nuuid=22222222-2222-4222-8222-222222222222\ntype=gsm\nautoconnect=false\n[gsm]\nauto-config=true\n[ipv4]\nmethod=auto\n[ipv6]\nmethod=disabled\n"

type call struct {
	program string
	args    []string
}
type fakeCommands struct {
	calls                 []call
	expected              Config
	activeSSID            string
	loadErr               error
	wrongSecret           bool
	unknownBoolean        bool
	cellActive            bool
	minimumActivationWait int
}

func cliEscape(s string) string { return strings.NewReplacer("\\", "\\\\", ":", "\\:").Replace(s) }
func (r *fakeCommands) Run(_ context.Context, program string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, call{program, append([]string(nil), args...)})
	if program == "/usr/sbin/iw" {
		if strings.Join(args, " ") != "dev wlan0 info" {
			return nil, errors.New("unexpected iw operation")
		}
		return []byte("Interface wlan0\n\tssid " + r.activeSSID + "\n\ttype AP\n"), nil
	}
	if program != "/usr/bin/nmcli" {
		return nil, errors.New("unexpected executable")
	}
	if args[0] == "-t" {
		if r.cellActive {
			return []byte("ufi-hotspot\nufi-cellular\n"), nil
		}
		return []byte("ufi-hotspot\nufi-usb-management\n"), nil
	}
	if len(args) > 4 && args[0] == "-w" && args[2] == "connection" && args[3] == "down" {
		r.cellActive = false
		return nil, nil
	}
	if len(args) > 1 && args[0] == "connection" && args[1] == "load" {
		return nil, r.loadErr
	}
	if len(args) > 4 && args[0] == "-w" && args[2] == "connection" && args[3] == "up" {
		wait, _ := strconv.Atoi(args[1])
		if wait < r.minimumActivationWait {
			return nil, context.DeadlineExceeded
		}
		return nil, nil
	}
	if args[0] == "--show-secrets" && args[len(args)-1] == "ufi-hotspot" {
		secret := r.expected.WiFi.Password
		if r.wrongSecret {
			secret = "wrong-readback"
		}
		return []byte(cliEscape(r.expected.WiFi.SSID) + "\n" + strconv.Itoa(r.expected.WiFi.Channel) + "\n" + cliEscape(secret) + "\n"), nil
	}
	if args[0] == "--show-secrets" && args[len(args)-1] == "ufi-cellular" {
		auto := "no"
		if r.expected.Cellular.AutoConfig {
			auto = "yes"
		}
		if r.unknownBoolean {
			auto = "--"
		}
		connect := "no"
		if r.expected.Cellular.AutoConnect {
			connect = "yes"
		}
		return []byte(auto + "\n" + cliEscape(r.expected.Cellular.APN) + "\n" + cliEscape(r.expected.Cellular.Username) + "\n" + cliEscape(r.expected.Cellular.Password) + "\n" + connect + "\n"), nil
	}
	if args[0] == "-g" {
		return []byte("100 (connected)\nufi-hotspot\n"), nil
	}
	return nil, errors.New("unexpected nmcli operation")
}

func TestMeasuredSlowAPDeactivationFitsActivationDeadline(t *testing.T) {
	b, r, _ := networkFixture(t)
	r.minimumActivationWait = 45
	c := changedConfig()
	r.expected = c
	r.activeSSID = c.WiFi.SSID
	if err := b.Apply(context.Background(), c); err != nil {
		t.Fatal("measured slow deactivation exceeds command budget")
	}
}

func TestWiFiChangesRetainTheRequestedManagementSubnet(t *testing.T) {
	b, _, dir := networkFixture(t)
	if err := b.Apply(context.Background(), changedConfig()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "ufi-hotspot.nmconnection"))
	if err != nil {
		t.Fatal(err)
	}
	profile, err := parseKeyFile(data)
	if err != nil {
		t.Fatal(err)
	}
	if profile["ipv4"]["method"] != "shared" || profile["ipv4"]["address1"] != "192.168.72.1/24" {
		t.Fatal("Wi-Fi edits lost the requested gateway or DHCP sharing")
	}
}

func TestRollbackStopsNewCellularConnection(t *testing.T) {
	b, r, _ := networkFixture(t)
	old, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if old.CellularWasActive {
		t.Fatal("fixture should begin offline")
	}
	c := initialConfig()
	c.Cellular.AutoConnect = true
	r.expected = c
	if err = b.Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	r.cellActive = true
	r.expected = initialConfig()
	if err = b.Restore(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if r.cellActive {
		t.Fatal("rollback left a newly enabled data connection active")
	}
}

func networkFixture(t *testing.T) (*NetworkBackend, *fakeCommands, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ufi-hotspot.nmconnection"), []byte(wifiFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ufi-cellular.nmconnection"), []byte(cellFixture), 0600); err != nil {
		t.Fatal(err)
	}
	r := &fakeCommands{expected: initialConfig(), activeSSID: "UFI-Test"}
	return NewNetworkBackend(dir, r), r, dir
}

func TestCellularProfileOmitsUnsetOptionalCredentials(t *testing.T) {
	for _, automatic := range []bool{true, false} {
		c := initialConfig()
		c.Cellular.AutoConfig = automatic
		if !automatic {
			c.Cellular.APN = "example.apn"
		}
		profile, err := parseKeyFile(renderCell(c, "22222222-2222-4222-8222-222222222222"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"apn", "username", "password"} {
			if value, present := profile["gsm"][name]; present && value == "" {
				t.Fatal("empty optional GSM property rejected by NetworkManager:", name)
			}
		}
		if profile["gsm"]["apn"] != c.Cellular.APN {
			t.Fatal("explicit APN was lost")
		}
	}
}

func TestProfileSnapshotRetainsOriginalBytes(t *testing.T) {
	b, _, _ := networkFixture(t)
	s, err := b.Snapshot(context.Background())
	if err != nil || !s.Config.Equal(initialConfig()) || string(s.Profiles["ufi-hotspot.nmconnection"]) != wifiFixture {
		t.Fatalf("unexpected private snapshot: %v", err)
	}
}

func TestSpecialSSIDAndPasswordsNeverEnterCommandArguments(t *testing.T) {
	b, r, dir := networkFixture(t)
	c := initialConfig()
	c.WiFi.SSID = "Lab $(true); :\\wifi"
	c.WiFi.Password = "sp ace\\;word123"
	c.WiFi.Channel = 6
	r.expected = c
	r.activeSSID = c.WiFi.SSID
	if err := b.Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := b.Verify(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	s, err := b.Snapshot(context.Background())
	if err != nil || !s.Config.Equal(c) {
		t.Fatalf("round-trip failed: %v", err)
	}
	for _, call := range r.calls {
		for _, arg := range call.args {
			if strings.Contains(arg, c.WiFi.Password) || strings.Contains(arg, c.WiFi.SSID) {
				t.Fatal("user value entered a command argument")
			}
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "ufi-hotspot.nmconnection"))
	for _, expected := range []string{"uuid=11111111-1111-4111-8111-111111111111", "pmf=1", "proto=rsn", "pairwise=ccmp", "psk=sp\\sace\\\\;word123"} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("missing profile property %s", expected)
		}
	}
}

func TestInvalidConfigCannotOverwriteProfiles(t *testing.T) {
	b, r, dir := networkFixture(t)
	c := initialConfig()
	c.WiFi.SSID = "name\n[evil]"
	if err := b.Apply(context.Background(), c); err == nil {
		t.Fatal("invalid input accepted")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "ufi-hotspot.nmconnection"))
	if string(data) != wifiFixture || len(r.calls) != 0 {
		t.Fatal("invalid configuration touched system")
	}
}

func TestControllerLoadRejectionIsNotSuccess(t *testing.T) {
	b, r, _ := networkFixture(t)
	r.loadErr = errors.New("controller rejected file")
	if err := b.Apply(context.Background(), changedConfig()); err == nil {
		t.Fatal("rejected profile reported success")
	}
}

func TestReadbackRequiresSecretAndDriverSSIDMatch(t *testing.T) {
	for _, secretMismatch := range []bool{false, true} {
		b, r, _ := networkFixture(t)
		r.wrongSecret = secretMismatch
		if !secretMismatch {
			r.activeSSID = "another-ssid"
		}
		if err := b.Verify(context.Background(), initialConfig()); err == nil {
			t.Fatal("mismatching driver/config accepted")
		}
	}
}

func TestUnknownControllerBooleanCannotBeTreatedAsDisabled(t *testing.T) {
	b, r, _ := networkFixture(t)
	c := initialConfig()
	c.Cellular.AutoConfig = false
	c.Cellular.APN = "example.apn"
	r.expected = c
	if err := b.Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	r.unknownBoolean = true
	if err := b.Verify(context.Background(), c); err == nil {
		t.Fatal("unknown boolean accepted as a disabled setting")
	}
}

func TestCellularOnlyChangeKeepsWiFiActive(t *testing.T) {
	b, r, _ := networkFixture(t)
	c := initialConfig()
	c.Cellular.AutoConfig = false
	c.Cellular.APN = "example.apn"
	r.expected = c
	if err := b.Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	for _, call := range r.calls {
		if strings.Contains(strings.Join(call.args, " "), "connection up") {
			t.Fatal("APN-only edit restarted Wi-Fi")
		}
	}
}

func TestRestoreRequiresKnownFilesAndControllerReadback(t *testing.T) {
	b, r, dir := networkFixture(t)
	old, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := changedConfig()
	r.expected = c
	r.activeSSID = c.WiFi.SSID
	if err = b.Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	r.expected = initialConfig()
	r.activeSSID = "UFI-Test"
	if err = b.Restore(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "ufi-hotspot.nmconnection"))
	if string(data) != wifiFixture {
		t.Fatal("original profile bytes not restored")
	}
	r.calls = nil
	old.Profiles["../../outside"] = []byte("unsafe")
	if err = b.Restore(context.Background(), old); err == nil || len(r.calls) != 0 {
		t.Fatal("unapproved restore path accepted")
	}
}
