package platform

import (
	"context"
	"encoding/json"
	"testing"
)

type joinedWiFiCommands struct {
	statusCommands
	stationsRead bool
}

func (r *joinedWiFiCommands) Run(ctx context.Context, program string, args ...string) ([]byte, error) {
	if program == "/usr/bin/nmcli" && len(args) > 1 && args[0] == "-g" && args[1] == "IP4.ADDRESS" {
		return []byte("127.0.0.1/8\n192.0.2.44/24\ninvalid\n169.254.1.2/16\n192.0.2.44/24\n"), nil
	}
	if program == "/usr/sbin/iw" && args[len(args)-1] == "info" {
		return []byte("Interface wlan0\n\tssid Home network\n\ttype managed\n\tchannel 6 (2437 MHz), width: 20 MHz\n"), nil
	}
	if program == "/usr/sbin/iw" && args[len(args)-1] == "dump" {
		r.stationsRead = true
	}
	return r.statusCommands.Run(ctx, program, args...)
}

func TestJoinedWiFiShowsObservedAddressWithoutInventingHotspotClients(t *testing.T) {
	c, _, _ := statusFixture(t)
	runner := &joinedWiFiCommands{}
	c.Runner = runner
	s := c.Collect(context.Background())
	data, _ := json.Marshal(s.WiFi)
	var wifi map[string]any
	if err := json.Unmarshal(data, &wifi); err != nil {
		t.Fatal(err)
	}
	addresses, ok := wifi["ipv4_addresses"].([]any)
	if !ok || len(addresses) != 1 || addresses[0] != "192.0.2.44" {
		t.Fatal("observed DHCP address absent, duplicated or unsafe", string(data))
	}
	if len(s.Clients) != 0 || runner.stationsRead {
		t.Fatal("upstream access point was presented as a downstream hotspot client")
	}
}
