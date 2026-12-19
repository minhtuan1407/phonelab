package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

func WiFiManagementRules(addresses []string) ([]byte, error) {
	if len(addresses) > 32 {
		return nil, errors.New("too_many_wifi_addresses")
	}
	var ips []string
	seen := map[string]bool{}
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address)
		if err != nil {
			return nil, errors.New("invalid_wifi_address")
		}
		ip := prefix.Addr()
		if !ip.Is4() {
			continue
		}
		if !ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast() {
			return nil, errors.New("invalid_wifi_address")
		}
		if seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		ips = append(ips, ip.String())
		if len(ips) > 8 {
			return nil, errors.New("too_many_wifi_addresses")
		}
	}
	rules := "flush set inet ufi_management wifi_ipv4\n"
	if len(ips) > 0 {
		rules += fmt.Sprintf("add element inet ufi_management wifi_ipv4 { %s }\n", strings.Join(ips, ", "))
	}
	return []byte(rules), nil
}

// SyncWiFiManagement changes only the owned address set. The caller has a
// fixed command and never accepts an IP address or nftables text from HTTP.
func SyncWiFiManagement(ctx context.Context, clear bool) error {
	var addresses []string
	if !clear {
		interfaces, err := net.Interfaces()
		if err != nil {
			return errors.New("wifi_addresses_unavailable")
		}
		for _, iface := range interfaces {
			if iface.Name != "wlan0" {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				return errors.New("wifi_addresses_unavailable")
			}
			for _, addr := range addrs {
				addresses = append(addresses, addr.String())
			}
		}
	}
	rules, err := WiFiManagementRules(addresses)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/nft", "-f", "-")
	cmd.Stdin = bytes.NewReader(rules)
	cmd.WaitDelay = time.Second
	if err = cmd.Run(); err != nil {
		return errors.New("management_address_update_failed")
	}
	return nil
}
