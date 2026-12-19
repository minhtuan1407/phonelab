package control

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const hotspotDNSOutput = "etc/NetworkManager/dnsmasq-shared.d/20-ufi-hotspot-dns.conf"
const hotspotDNSReceipt = "run/ufi-router-hotspot-dns.receipt"

func boundedDNSRead(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("hotspot_dns_read_failed")
	}
	return data, nil
}

func dnsBootID(root string) (string, error) {
	data, err := boundedDNSRead(filepath.Join(root, "proc/sys/kernel/random/boot_id"), 128)
	id := strings.TrimSpace(string(data))
	if err != nil || !uuidPattern.MatchString(id) {
		return "", errors.New("boot_id_unavailable")
	}
	return id, nil
}

// OpenRC calls the generator in NetworkManager's start_pre, before spawning
// the daemon. Refuse late/manual generation, including installations on a
// running system. PID files are not reliable with supervise-daemon.
func requireNetworkManagerStopped(root string) error {
	entries, err := os.ReadDir(filepath.Join(root, "proc"))
	if err != nil {
		return errors.New("hotspot_dns_process_check_failed")
	}
	for _, entry := range entries {
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		comm, err := boundedDNSRead(filepath.Join(root, "proc", entry.Name(), "comm"), 256)
		if os.IsNotExist(err) {
			continue
		} // A process may exit during the scan.
		if err != nil {
			return errors.New("hotspot_dns_process_check_failed")
		}
		if strings.TrimSpace(string(comm)) == "NetworkManager" {
			return errors.New("hotspot_dns_networkmanager_running")
		}
	}
	return nil
}

func dnsReceipt(boot string, output []byte) []byte {
	return []byte(fmt.Sprintf("%s\n%x\n", boot, sha256.Sum256(output)))
}

// PrepareHotspotDNS is a startup-only operation. A receipt means the exact
// policy was read back before NetworkManager started in this boot. It does
// not claim a client renewed its lease or successfully queried those servers.
func PrepareHotspotDNS(root string) error {
	receipt := filepath.Join(root, hotspotDNSReceipt)
	if err := os.Remove(receipt); err != nil && !os.IsNotExist(err) {
		return errors.New("hotspot_dns_receipt_clear_failed")
	}
	if err := requireNetworkManagerStopped(root); err != nil {
		return err
	}
	boot, err := dnsBootID(root)
	if err != nil {
		return err
	}
	profile := filepath.Join(root, "etc/NetworkManager/system-connections", wifiFile)
	output := filepath.Join(root, hotspotDNSOutput)
	if err = GenerateHotspotDNS(profile, output); err != nil {
		return err
	}
	data, err := boundedDNSRead(output, 512)
	if err != nil {
		return errors.New("hotspot_dns_readback_failed")
	}
	// Re-read desired metadata to reject an intervening profile change as well
	// as a replaced output. Generation itself also verifies its write readback.
	profileData, err := boundedDNSRead(profile, 16384)
	if err != nil {
		return errors.New("hotspot_dns_readback_failed")
	}
	parsed, err := parseKeyFile(profileData)
	if err != nil {
		return err
	}
	servers, err := hotspotDNSPolicy(parsed)
	if err != nil || !bytes.Equal(data, renderHotspotDNS(servers)) {
		return errors.New("hotspot_dns_readback_failed")
	}
	if err = requireNetworkManagerStopped(root); err != nil {
		return err
	}
	if err = WritePrivate(receipt, dnsReceipt(boot, data)); err != nil {
		// Atomic replacement can fail after rename during directory sync.
		// A failed generator must not leave a success receipt behind.
		_ = os.Remove(receipt)
		return errors.New("hotspot_dns_receipt_write_failed")
	}
	return nil
}

func verifyGeneratedHotspotDNS(root string, servers []string) error {
	boot, err := dnsBootID(root)
	if err != nil {
		return err
	}
	expected := renderHotspotDNS(servers)
	data, err := boundedDNSRead(filepath.Join(root, hotspotDNSOutput), 512)
	if err != nil || !bytes.Equal(data, expected) {
		return errors.New("hotspot_dns_policy_unverified")
	}
	receipt, err := boundedDNSRead(filepath.Join(root, hotspotDNSReceipt), 128)
	if err != nil || !bytes.Equal(receipt, dnsReceipt(boot, expected)) {
		return errors.New("hotspot_dns_generation_unverified")
	}
	return nil
}
