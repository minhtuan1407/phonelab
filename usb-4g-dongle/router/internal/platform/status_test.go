package platform

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type statusCommands struct {
	fail         bool
	networkState string
}

func (r *statusCommands) Run(_ context.Context, program string, args ...string) ([]byte, error) {
	if r.fail {
		return nil, errors.New("fixture-sensitive-command-detail")
	}
	switch program {
	case "/usr/bin/nmcli":
		if r.networkState != "" {
			return []byte("wlan0:wifi:connected:ufi-hotspot\nwwan0qmi0:gsm:" + r.networkState + ":\n"), nil
		}
		return []byte("wlan0:wifi:connected:ufi-hotspot\nusb0:ethernet:connected:ufi-usb-management\nwwan0qmi0:gsm:disconnected:\n"), nil
	case "/usr/bin/mmcli":
		return []byte(`{"modem":{"generic":{"state":"registered","equipment-identifier":"fixture-private-device-identity","own-numbers":["fixture-private-phone-number"],"revision":"fixture-modem","access-technologies":["umts"],"unlock-required":"sim-pin2","signal-quality":{"value":"73","recent":"yes"}},"3gpp":{"registration-state":"home","operator-name":"Fixture operator","imei":"fixture-private-imei"}}}`), nil
	case "/usr/sbin/iw":
		if args[len(args)-1] == "info" {
			return []byte("Interface wlan0\n\tssid UFI-Test\n\ttype AP\n\tchannel 1 (2412 MHz), width: 20 MHz\n"), nil
		}
		return []byte("Station 02:00:00:00:00:01 (on wlan0)\n\tsignal: -42 dBm\n\tauthorized: yes\n"), nil
	}
	return nil, errors.New("unexpected status command")
}

func put(t *testing.T, root, path, value string) {
	t.Helper()
	name := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func statusFixture(t *testing.T) (*Collector, string, time.Time) {
	t.Helper()
	root := t.TempDir()
	now := time.Unix(1700000000, 0)
	put(t, root, "proc/stat", "cpu 100 0 40 860 0 0 0 0\n")
	put(t, root, "proc/meminfo", "MemTotal: 327680 kB\nMemAvailable: 200000 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	put(t, root, "proc/uptime", "123.5 420.5\n")
	put(t, root, "proc/sys/kernel/random/boot_id", "fixture-boot\n")
	put(t, root, "sys/devices/system/cpu/online", "0-3\n")
	put(t, root, "sys/class/thermal/thermal_zone0/temp", "61000\n")
	put(t, root, "var/lib/NetworkManager/dnsmasq-wlan0.leases", "1700000100 02:00:00:00:00:01 192.168.72.10 fixture-client *\n")
	for name, vals := range map[string][2]string{"wlan0": {"1", "2"}, "usb0": {"3", "4"}, "wwan0": {"5", "6"}, "wwan1": {"7", "8"}} {
		put(t, root, "sys/class/net/"+name+"/statistics/rx_bytes", vals[0])
		put(t, root, "sys/class/net/"+name+"/statistics/tx_bytes", vals[1])
	}
	c := NewCollector(root, &statusCommands{})
	c.Now = func() time.Time { return now }
	return c, root, now
}

func TestMetricsUseObservedResourcesAndCounterDeltas(t *testing.T) {
	c, root, _ := statusFixture(t)
	first := c.Collect(context.Background())
	if first.CPU.Cores != 4 || first.CPU.BusyPercent != nil || first.Memory == nil || first.Memory.TotalBytes != 327680*1024 || first.Memory.AvailableBytes != 200000*1024 {
		t.Fatalf("unexpected initial metrics %+v", first)
	}
	if first.TemperatureC == nil || *first.TemperatureC != 61 || first.UptimeSeconds == nil || *first.UptimeSeconds != 123.5 {
		t.Fatal("temperature or uptime mismatch")
	}
	put(t, root, "proc/stat", "cpu 140 0 60 1000 0 0 0 0\n")
	second := c.Collect(context.Background())
	if second.CPU.BusyPercent == nil || math.Abs(*second.CPU.BusyPercent-30) > .001 {
		t.Fatal("CPU delta incorrect")
	}
	if second.Traffic.Cellular == nil || second.Traffic.Cellular.RXBytes != 12 || second.Traffic.Cellular.TXBytes != 14 {
		t.Fatal("WWAN counters not aggregated")
	}
}

func TestRegistrationIsDistinctFromDataAndInternet(t *testing.T) {
	c, _, _ := statusFixture(t)
	s := c.Collect(context.Background())
	if s.Cellular.State != "registered" || s.Cellular.Registration != "home" || s.Cellular.DataConnected == nil || *s.Cellular.DataConnected || s.Cellular.Internet != "not_tested" {
		t.Fatalf("incorrect cellular state %+v", s.Cellular)
	}
	if s.Cellular.SignalQuality == nil || *s.Cellular.SignalQuality != 73 || !s.Cellular.SignalRecent || len(s.Cellular.Technologies) != 1 || s.Cellular.Technologies[0] != "umts" {
		t.Fatal("signal/technology mismatch")
	}
}

func TestStatusDropsDeviceAndSubscriberIdentifiers(t *testing.T) {
	c, _, _ := statusFixture(t)
	data, err := json.Marshal(c.Collect(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fixture-private-device-identity", "fixture-private-phone-number", "fixture-private-imei"} {
		if strings.Contains(string(data), private) {
			t.Fatal("private modem identity escaped")
		}
	}
}

func TestConnectedClientsJoinActualStationAndDHCPLease(t *testing.T) {
	c, _, _ := statusFixture(t)
	s := c.Collect(context.Background())
	if len(s.Clients) != 1 || s.Clients[0].IP != "192.168.72.10" || s.Clients[0].Hostname != "fixture-client" || s.Clients[0].SignalDBM == nil || *s.Clients[0].SignalDBM != -42 {
		t.Fatalf("unexpected clients %+v", s.Clients)
	}
}

func TestExpiredOrForeignLeaseDoesNotInventClientAddress(t *testing.T) {
	c, root, _ := statusFixture(t)
	for _, lease := range []string{"1600000000 02:00:00:00:00:01 192.168.72.10 expired *\n", "1700000100 02:00:00:00:00:01 198.51.100.53 foreign *\n", "1700000100 02:00:00:00:00:01 192.168.4.10 old-subnet *\n"} {
		put(t, root, "var/lib/NetworkManager/dnsmasq-wlan0.leases", lease)
		s := c.Collect(context.Background())
		if len(s.Clients) != 1 || s.Clients[0].IP != "" {
			t.Fatal("invalid address attributed to client")
		}
	}
}

func TestUnavailableObservationsRemainUnknown(t *testing.T) {
	c, root, _ := statusFixture(t)
	c.Runner = &statusCommands{fail: true}
	os.Remove(filepath.Join(root, "proc/meminfo"))
	os.Remove(filepath.Join(root, "sys/class/thermal/thermal_zone0/temp"))
	s := c.Collect(context.Background())
	if s.Memory != nil || s.TemperatureC != nil || s.Cellular.DataConnected != nil || s.Cellular.SignalQuality != nil || s.WiFi.State != "unknown" || len(s.Unavailable) == 0 {
		t.Fatal("missing data presented as real zero/false")
	}
	data, _ := json.Marshal(s)
	if strings.Contains(string(data), "fixture-sensitive-command-detail") {
		t.Fatal("command stderr disclosed")
	}
}

func TestCachedSnapshotHasBoundedFreshness(t *testing.T) {
	c, _, now := statusFixture(t)
	s := c.Collect(context.Background())
	if s.WithAge(now.Add(3 * time.Second)).Stale {
		t.Fatal("fresh snapshot stale")
	}
	if !s.WithAge(now.Add(16*time.Second)).Stale || !s.WithAge(now.Add(-time.Second)).Stale {
		t.Fatal("old/future observation accepted as fresh")
	}
}

func TestCPUResetDoesNotShowAnInventedLoad(t *testing.T) {
	c, root, _ := statusFixture(t)
	c.Collect(context.Background())
	put(t, root, "proc/stat", "cpu 1 0 1 1 0 0 0 0\n")
	s := c.Collect(context.Background())
	if s.CPU.BusyPercent != nil {
		t.Fatal("reset counter produced fake load")
	}
}

func TestNonFiniteKernelValuesAreUnavailable(t *testing.T) {
	c, root, _ := statusFixture(t)
	put(t, root, "proc/uptime", "Inf 0\n")
	s := c.Collect(context.Background())
	if s.UptimeSeconds != nil {
		t.Fatal("infinite uptime accepted")
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatal("observation broke status JSON")
	}
}

func TestUnrecognizedNetworkStateIsNotDisconnected(t *testing.T) {
	c, _, _ := statusFixture(t)
	c.Runner = &statusCommands{networkState: "unknown"}
	s := c.Collect(context.Background())
	if s.Cellular.DataConnected != nil {
		t.Fatal("unknown connection treated as disconnected")
	}
}

func TestSystemInformationComesFromDeviceFiles(t *testing.T) {
	c, root, _ := statusFixture(t)
	put(t, root, "etc/hostname", "ufi-fixture\n")
	put(t, root, "proc/sys/kernel/osrelease", "6.6.0-fixture\n")
	put(t, root, "usr/lib/os-release", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n")
	s := c.Collect(context.Background())
	if s.System.Hostname != "ufi-fixture" || s.System.Kernel != "6.6.0-fixture" || s.System.Distribution != "Debian GNU/Linux 13 (trixie)" {
		t.Fatal("device metadata missing or invented")
	}
}
