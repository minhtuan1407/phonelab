package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clientDocument(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(initialConfig())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc["wifi_client"] = fields
	data, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type coldProfileBackend interface {
	Stage(context.Context, Config) error
	RestoreSaved(context.Context, Checkpoint) error
}

func desiredClient() Config {
	c := initialConfig()
	c.WiFiClient = WiFiClient{Enabled: true, SSID: "Home :\\ network", Password: "fixture-client-secret"}
	return c
}

func TestWiFiOnlyStagePreservesExactCellularProfile(t *testing.T) {
	b, _, dir := networkFixture(t)
	if err := b.Stage(context.Background(), desiredClient()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, cellFile))
	if err != nil || !bytes.Equal(data, []byte(cellFixture)) {
		t.Fatal("Wi-Fi staging rewrote the unchanged cellular profile", err)
	}
}

func TestColdClientProfilesPreserveHotspotAndRestoreExactOriginals(t *testing.T) {
	b, r, dir := networkFixture(t)
	cold, ok := any(b).(coldProfileBackend)
	if !ok {
		t.Fatal("network backend cannot stage Wi-Fi without live activation")
	}
	before, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := desiredClient()
	if err = cold.Stage(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	after, err := b.Snapshot(context.Background())
	if err != nil || !after.Config.Equal(want) {
		t.Fatal("client settings did not survive the keyfile round-trip", err)
	}
	for _, name := range []string{"ufi-hotspot.nmconnection", "ufi-client.nmconnection"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("Wi-Fi keyfile is not private")
		}
	}
	ap, _ := parseKeyFile(after.Profiles["ufi-hotspot.nmconnection"])
	client, _ := parseKeyFile(after.Profiles["ufi-client.nmconnection"])
	if ap["connection"]["autoconnect"] != "false" || client["connection"]["autoconnect"] != "true" || client["802-11-wireless"]["mode"] != "infrastructure" || client["ipv4"]["method"] != "auto" {
		t.Fatal("both modes could start, or client DHCP was lost")
	}
	for _, call := range r.calls {
		args := strings.Join(call.args, " ")
		if strings.Contains(args, "connection up") || strings.Contains(args, "connection down") || strings.Contains(args, want.WiFiClient.Password) || strings.Contains(args, want.WiFiClient.SSID) {
			t.Fatal("staging activated the radio or put credentials in arguments")
		}
	}
	if err = cold.RestoreSaved(context.Background(), before); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, "ufi-client.nmconnection")); !os.IsNotExist(err) {
		t.Fatal("rollback retained a new client profile")
	}
	restored, err := b.Snapshot(context.Background())
	if err != nil || !bytes.Equal(restored.Profiles["ufi-hotspot.nmconnection"], before.Profiles["ufi-hotspot.nmconnection"]) {
		t.Fatal("rollback did not restore exact hotspot bytes")
	}
}

type clientCommands struct {
	base      *fakeCommands
	address   string
	wrongSSID bool
}

func (r *clientCommands) Run(ctx context.Context, program string, args ...string) ([]byte, error) {
	if program == "/usr/sbin/iw" {
		ssid := r.base.expected.WiFiClient.SSID
		if r.wrongSSID {
			ssid = "Another network"
		}
		return []byte("Interface wlan0\n\ttype managed\n\tssid " + ssid + "\n"), nil
	}
	if program == "/usr/bin/nmcli" && len(args) > 0 {
		if args[0] == "--show-secrets" && args[len(args)-1] == "ufi-client" {
			return []byte(cliEscape(r.base.expected.WiFiClient.SSID) + "\n" + cliEscape(r.base.expected.WiFiClient.Password) + "\n"), nil
		}
		if args[0] == "-g" && args[1] == "IP4.ADDRESS" {
			return []byte(r.address), nil
		}
		if args[0] == "-g" {
			return []byte("100 (connected)\nufi-client\n"), nil
		}
	}
	return r.base.Run(ctx, program, args...)
}

func TestClientReadbackRequiresAssociationAndUsableDHCPAddress(t *testing.T) {
	b, r, _ := networkFixture(t)
	cold, ok := any(b).(coldProfileBackend)
	if !ok {
		t.Fatal("no cold profile backend")
	}
	c := desiredClient()
	if err := cold.Stage(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	r.expected = c
	client := &clientCommands{base: r, address: "192.0.2.44/24\n"}
	b.runner = client
	if err := b.Verify(context.Background(), c); err != nil {
		t.Fatal("a valid joined client was rejected", err)
	}
	for _, address := range []string{"", "0.0.0.0/24\n", "127.0.0.1/8\n", "169.254.1.2/16\n", "not-an-address\n"} {
		client.address = address
		if err := b.Verify(context.Background(), c); err == nil {
			t.Fatal("unusable client address accepted")
		}
	}
	client.address = "192.0.2.44/24\n"
	client.wrongSSID = true
	if err := b.Verify(context.Background(), c); err == nil {
		t.Fatal("association to the wrong SSID accepted")
	}
}

func TestClientRestoreRejectsUnownedProfilePaths(t *testing.T) {
	b, _, _ := networkFixture(t)
	cold, ok := any(b).(coldProfileBackend)
	if !ok {
		t.Fatal("no cold profile backend")
	}
	before, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before.Profiles["../other"] = []byte("unowned")
	if err = cold.RestoreSaved(context.Background(), before); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("unowned restore path was not refused")
	}
}

func TestCellularRollbackRetainsBothActiveAndCachedWiFiClients(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		b, r, _ := networkFixture(t)
		ctx := context.Background()
		c := desiredClient()
		c.WiFiClient.Enabled = enabled
		if err := b.Stage(ctx, c); err != nil {
			t.Fatal(err)
		}
		r.expected = c
		if enabled {
			b.runner = &clientCommands{base: r, address: "192.0.2.44/24\n"}
		}
		before, err := b.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		changed := c
		changed.Cellular.AutoConfig = false
		changed.Cellular.APN = "example.apn"
		if err = b.Apply(ctx, changed); err != nil {
			t.Fatal(err)
		}
		if err = b.Restore(ctx, before); err != nil {
			t.Fatal("cellular recovery rejected the saved client profile", err)
		}
		after, err := b.Snapshot(ctx)
		if err != nil || !after.Config.Equal(c) {
			t.Fatal("cellular recovery changed Wi-Fi selection", err)
		}
		for name, data := range before.Profiles {
			if !bytes.Equal(after.Profiles[name], data) {
				t.Fatal("cellular recovery changed saved Wi-Fi bytes")
			}
		}
		for _, call := range r.calls {
			if strings.Contains(strings.Join(call.args, " "), "connection up ufi-") {
				t.Fatal("cellular recovery activated Wi-Fi")
			}
		}
	}
}

func TestCellularRollbackDoesNotReactivateTheOriginalHotspot(t *testing.T) {
	b, r, _ := networkFixture(t)
	ctx := context.Background()
	before, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := initialConfig()
	c.Cellular.AutoConfig = false
	c.Cellular.APN = "example.apn"
	if err = b.Apply(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err = b.Restore(ctx, before); err != nil {
		t.Fatal(err)
	}
	for _, call := range r.calls {
		if strings.Contains(strings.Join(call.args, " "), "connection up ufi-hotspot") {
			t.Fatal("cellular-only rollback reactivated the fragile Wi-Fi driver")
		}
	}
}

func TestWiFiClientConfigurationIsAcceptedAndSecretIsRedacted(t *testing.T) {
	data := clientDocument(t, map[string]any{"enabled": true, "ssid": "Home network", "password": "fixture-client-secret"})
	c, err := DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("valid existing-network configuration rejected: %v", err)
	}
	private, _ := json.Marshal(c)
	public, _ := json.Marshal(c.Public())
	if !bytes.Contains(private, []byte("fixture-client-secret")) || bytes.Contains(public, []byte("fixture-client-secret")) {
		t.Fatal("client secret was lost privately or disclosed publicly")
	}
	if !bytes.Contains(public, []byte(`"ssid":"Home network"`)) {
		t.Fatal("public settings lost the client network")
	}
}

func TestWiFiClientInvalidNamesAndCredentialsAreRejected(t *testing.T) {
	for _, item := range []struct{ ssid, password string }{
		{"", "fixture-client-secret"}, {strings.Repeat("x", 33), "fixture-client-secret"},
		{"bad\nnetwork", "fixture-client-secret"}, {"bad\u2028network", "fixture-client-secret"},
		{"Home network", "short"}, {"Home network", "passwordé"}, {"Home network", strings.Repeat("x", 64)},
	} {
		data := clientDocument(t, map[string]any{"enabled": true, "ssid": item.ssid, "password": item.password})
		if _, err := DecodeConfig(bytes.NewReader(data)); err == nil {
			t.Fatal("invalid client settings accepted")
		}
	}
}
