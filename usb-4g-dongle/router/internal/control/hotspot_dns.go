package control

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const hotspotDNSKey = "ufi.hotspot-dns"

func hotspotDNSPolicy(profile keyFile) ([]string, error) {
	value := profile["user"][hotspotDNSKey]
	if value == "" {
		return nil, nil
	}
	servers := strings.Split(value, ",")
	if err := validateHotspotDNS(servers); err != nil {
		return nil, err
	}
	return servers, nil
}

func renderWiFiMetadata(c Config, original keyFile) []byte {
	data := renderWiFi(c, original["connection"]["uuid"])
	metadata := map[string]string{}
	for k, v := range original["user"] {
		metadata[k] = v
	}
	delete(metadata, hotspotDNSKey)
	if len(c.WiFi.DNS) > 0 {
		metadata[hotspotDNSKey] = strings.Join(c.WiFi.DNS, ",")
	}
	if len(metadata) == 0 {
		return data
	}
	keys := make([]string, 0, len(metadata))
	for k := range metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out strings.Builder
	out.Write(data)
	out.WriteString("\n[user]\n")
	for _, k := range keys {
		fmt.Fprintf(&out, "%s=%s\n", k, escapeKey(metadata[k]))
	}
	return []byte(out.String())
}

// GenerateHotspotDNS runs before NetworkManager starts. This config only
// advertises DHCP DNS servers to hotspot clients. It never changes uplink DNS.
func GenerateHotspotDNS(profilePath, outputPath string) error {
	f, err := os.Open(profilePath)
	if err != nil {
		return errors.New("hotspot_profile_unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(f, 16385))
	f.Close()
	if err != nil {
		return errors.New("hotspot_profile_unavailable")
	}
	profile, err := parseKeyFile(data)
	if err != nil {
		return err
	}
	if profile["connection"]["id"] != wifiID || !uuidPattern.MatchString(profile["connection"]["uuid"]) || profile["802-11-wireless"]["mode"] != "ap" || profile["ipv4"]["method"] != "shared" {
		return errors.New("unrecognized_owned_profile")
	}
	servers, err := hotspotDNSPolicy(profile)
	if err != nil {
		return err
	}
	output := renderHotspotDNS(servers)
	if err = os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return errors.New("hotspot_dns_write_failed")
	}
	if err = WritePrivate(outputPath, output); err != nil {
		return errors.New("hotspot_dns_write_failed")
	}
	data, err = boundedDNSRead(outputPath, 512)
	if err != nil || !bytes.Equal(data, output) {
		return errors.New("hotspot_dns_readback_failed")
	}
	return nil
}

func renderHotspotDNS(servers []string) []byte {
	output := "# Managed hotspot DHCP DNS policy.\n"
	if len(servers) > 0 {
		output += "dhcp-option=option:dns-server," + strings.Join(servers, ",") + "\n"
	}
	return []byte(output)
}
