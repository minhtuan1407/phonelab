package control

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHotspotDNSValidationAndOldConfigCompatibility(t *testing.T) {
	for _, dns := range [][]string{nil, {}, {"192.0.2.53", "192.168.50.1", "10.0.0.53", "203.0.113.53"}} {
		c := initialConfig()
		c.WiFi.DNS = dns
		data, _ := json.Marshal(c)
		got, err := DecodeConfig(bytes.NewReader(data))
		if err != nil || !got.Equal(c) {
			t.Fatalf("valid policy rejected: %v", err)
		}
	}
	for _, dns := range [][]string{{"127.0.0.1"}, {"0.0.0.0"}, {"224.0.0.1"}, {"255.255.255.255"}, {"https://192.0.2.53"}, {"::1"}, {"192.0.2.053"}, {" 192.0.2.53"}, {"192.0.2.53", "192.0.2.53"}, {"192.0.2.53", "198.51.100.55", "198.51.100.56", "198.51.100.57", "198.51.100.58"}} {
		c := initialConfig()
		c.WiFi.DNS = dns
		if c.Validate() == nil {
			t.Fatalf("invalid policy accepted: %q", dns)
		}
	}
}

func TestHotspotDNSStageRetainsMetadataAndRollbackBytes(t *testing.T) {
	b, r, dir := networkFixture(t)
	ctx := context.Background()
	original := wifiFixture + "\n[user]\nother.owner=retained\\svalue\nufi.hotspot-dns=203.0.113.53\n"
	if err := os.WriteFile(filepath.Join(dir, wifiFile), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(before.Config.WiFi.DNS, ",") != "203.0.113.53" {
		t.Fatal("saved metadata not read")
	}
	c := before.Config
	c.WiFi.DNS = []string{"192.0.2.53", "192.168.50.53"}
	if err = b.Stage(ctx, c); err != nil {
		t.Fatal(err)
	}
	after, err := b.Snapshot(ctx)
	if err != nil || !after.Config.Equal(c) {
		t.Fatal("DNS not retained", err)
	}
	parsed, _ := parseKeyFile(after.Profiles[wifiFile])
	if parsed["user"]["other.owner"] != "retained value" {
		t.Fatal("unrelated user metadata lost")
	}
	for _, call := range r.calls {
		if strings.Contains(strings.Join(call.args, " "), "connection up") || strings.Contains(strings.Join(call.args, " "), "connection down") {
			t.Fatal("staging touched radio")
		}
	}
	if err = b.RestoreSaved(ctx, before); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(filepath.Join(dir, wifiFile))
	if !bytes.Equal(restored, []byte(original)) {
		t.Fatal("rollback changed metadata bytes")
	}
	c.WiFi.DNS = nil
	if err = b.Stage(ctx, c); err != nil {
		t.Fatal(err)
	}
	automatic, err := b.Snapshot(ctx)
	if err != nil || len(automatic.Config.WiFi.DNS) != 0 {
		t.Fatal("Auto did not clear policy", err)
	}
}

func TestHotspotDNSGeneratorAdvertisesOnlyDHCPAndClearsAuto(t *testing.T) {
	b, _, dir := networkFixture(t)
	c := initialConfig()
	c.WiFi.DNS = []string{"192.0.2.53", "192.168.50.53"}
	if err := b.Stage(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "dnsmasq-shared.d", "20-ufi-hotspot-dns.conf")
	if err := GenerateHotspotDNS(filepath.Join(dir, wifiFile), out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if string(data) != "# Managed hotspot DHCP DNS policy.\ndhcp-option=option:dns-server,192.0.2.53,192.168.50.53\n" {
		t.Fatalf("unexpected dnsmasq policy %q", data)
	}
	c.WiFi.DNS = nil
	if err := b.Stage(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := GenerateHotspotDNS(filepath.Join(dir, wifiFile), out); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(out)
	if strings.Contains(string(data), "dhcp-option") {
		t.Fatal("Auto retained custom DHCP DNS")
	}
	if err := os.WriteFile(filepath.Join(dir, wifiFile), []byte(wifiFixture+"\n[user]\nufi.hotspot-dns=192.0.2.53,127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := GenerateHotspotDNS(filepath.Join(dir, wifiFile), out); err == nil {
		t.Fatal("invalid startup policy accepted")
	}
}

func TestDNSOnlyChangeRequiresColdStaging(t *testing.T) {
	b, r, _ := networkFixture(t)
	c := initialConfig()
	c.WiFi.DNS = []string{"192.0.2.53"}
	if !wifiChanged(initialConfig(), c) {
		t.Fatal("DNS change bypasses restart")
	}
	if err := b.Apply(context.Background(), c); err == nil {
		t.Fatal("DNS accepted through live apply")
	}
	for _, call := range r.calls {
		if strings.Contains(strings.Join(call.args, " "), "connection load") {
			t.Fatal("DNS loaded on live radio")
		}
	}
}

func TestColdDNSReadbackRequiresSuccessfulBootGeneration(t *testing.T) {
	b, _, dir := networkFixture(t)
	dnsBootFixture(t, b, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Saved profile and radio agree, but no startup generation receipt exists.
	if err := b.VerifyAfterBoot(ctx, initialConfig()); err == nil {
		t.Fatal("cold verification accepted saved DNS metadata without successful boot generation")
	}
	if err := b.Verify(ctx, initialConfig()); err != nil {
		t.Fatal("ordinary legacy readback must remain available", err)
	}
}

func dnsBootFixture(t *testing.T, b *NetworkBackend, dir string) string {
	t.Helper()
	root := t.TempDir()
	b.dnsRoot = root
	for _, path := range []string{"proc/sys/kernel/random", "run", "etc/NetworkManager"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(dir, filepath.Join(root, "etc/NetworkManager/system-connections")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/sys/kernel/random/boot_id"), []byte("11111111-1111-4111-8111-111111111111\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestColdDNSGenerationReadbackAndRestoration(t *testing.T) {
	b, _, dir := networkFixture(t)
	root := dnsBootFixture(t, b, dir)
	ctx := context.Background()
	c := initialConfig()
	c.WiFi.DNS = []string{"192.0.2.53", "203.0.113.53"}
	before, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Stage(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err = PrepareHotspotDNS(root); err != nil {
		t.Fatal(err)
	}
	if err = b.VerifyAfterBoot(ctx, c); err != nil {
		t.Fatal("generated custom policy not verified", err)
	}
	for _, p := range []string{hotspotDNSOutput, hotspotDNSReceipt} {
		info, err := os.Stat(filepath.Join(root, p))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe generated file", p, err)
		}
	}
	if err = b.RestoreSaved(ctx, before); err != nil {
		t.Fatal(err)
	}
	if err = b.VerifyAfterBoot(ctx, before.Config); err == nil {
		t.Fatal("automatic restoration accepted stale custom output")
	}
	if err = PrepareHotspotDNS(root); err != nil {
		t.Fatal(err)
	}
	if err = b.VerifyAfterBoot(ctx, before.Config); err != nil {
		t.Fatal("automatic generation not verified", err)
	}
	data, _ := os.ReadFile(filepath.Join(root, hotspotDNSOutput))
	if string(data) != "# Managed hotspot DHCP DNS policy.\n" {
		t.Fatal("automatic kept override")
	}
}

func TestColdDNSRejectsMissingStaleAndFailedGeneration(t *testing.T) {
	for _, damage := range []string{"missing-output", "missing-receipt", "stale-boot", "altered-output", "failed-generation", "late-generation", "receipt-write-failed"} {
		t.Run(damage, func(t *testing.T) {
			b, _, dir := networkFixture(t)
			root := dnsBootFixture(t, b, dir)
			if err := PrepareHotspotDNS(root); err != nil {
				t.Fatal(err)
			}
			output, receipt := filepath.Join(root, hotspotDNSOutput), filepath.Join(root, hotspotDNSReceipt)
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			remove := func(path string) {
				t.Helper()
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			switch damage {
			case "missing-output":
				remove(output)
			case "missing-receipt":
				remove(receipt)
			case "stale-boot":
				write(filepath.Join(root, "proc/sys/kernel/random/boot_id"), "22222222-2222-4222-8222-222222222222\n")
			case "altered-output":
				write(output, "# Managed hotspot DHCP DNS policy.\ndhcp-option=option:dns-server,203.0.113.53\n")
			case "failed-generation":
				remove(output)
				if err := os.Mkdir(output, 0700); err != nil {
					t.Fatal(err)
				}
				if err := PrepareHotspotDNS(root); err == nil {
					t.Fatal("unreplaceable output accepted")
				}
			case "late-generation":
				if err := os.Mkdir(filepath.Join(root, "proc/123"), 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(root, "proc/123/comm"), "NetworkManager\n")
				if err := PrepareHotspotDNS(root); err == nil {
					t.Fatal("post-start generation claimed startup policy")
				}
			case "receipt-write-failed":
				remove(receipt)
				if err := os.Mkdir(receipt, 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(receipt, "keep"), "not a file")
				if err := PrepareHotspotDNS(root); err == nil {
					t.Fatal("unclearable receipt accepted")
				}
			}
			if err := b.VerifyAfterBoot(context.Background(), initialConfig()); err == nil {
				t.Fatal("unproven DNS activation accepted")
			}
			if damage == "failed-generation" || damage == "late-generation" {
				if _, err := os.Stat(receipt); !os.IsNotExist(err) {
					t.Fatal("failure retained success receipt")
				}
			}
		})
	}
}
