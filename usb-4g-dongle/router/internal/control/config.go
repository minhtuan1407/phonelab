package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type WiFi struct {
	SSID     string   `json:"ssid"`
	Password string   `json:"password,omitempty"`
	Channel  int      `json:"channel"`
	DNS      []string `json:"dns,omitempty"`
}

type WiFiClient struct {
	Enabled  bool   `json:"enabled"`
	SSID     string `json:"ssid"`
	Password string `json:"password,omitempty"`
}

type Cellular struct {
	AutoConfig    bool   `json:"auto_config"`
	APN           string `json:"apn"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	ClearPassword bool   `json:"clear_password,omitempty"`
	AutoConnect   bool   `json:"auto_connect"`
}

type Config struct {
	Version    int        `json:"version"`
	WiFi       WiFi       `json:"wifi"`
	WiFiClient WiFiClient `json:"wifi_client"`
	Cellular   Cellular   `json:"cellular"`
}

// Equal treats an omitted DNS policy and an empty policy as automatic.
func (w WiFi) Equal(other WiFi) bool {
	return w.SSID == other.SSID && w.Password == other.Password && w.Channel == other.Channel && slices.Equal(w.DNS, other.DNS)
}

func (c Config) Equal(other Config) bool {
	return c.Version == other.Version && c.WiFi.Equal(other.WiFi) && c.WiFiClient == other.WiFiClient && c.Cellular == other.Cellular
}

func validateHotspotDNS(servers []string) error {
	if len(servers) > 4 {
		return errors.New("invalid_hotspot_dns")
	}
	seen := map[netip.Addr]bool{}
	for _, server := range servers {
		ip, err := netip.ParseAddr(server)
		if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsLoopback() || seen[ip] {
			return errors.New("invalid_hotspot_dns")
		}
		seen[ip] = true
	}
	return nil
}

func (c Config) Public() Config {
	c.WiFi.Password = ""
	c.WiFiClient.Password = ""
	c.Cellular.Password = ""
	c.Cellular.ClearPassword = false
	return c
}

func printableASCII(s string, maximum int) bool {
	if len(s) > maximum {
		return false
	}
	for _, ch := range s {
		if ch < 32 || ch > 126 {
			return false
		}
	}
	return true
}

func (c Config) Validate() error {
	if c.Version != 1 {
		return errors.New("unsupported_config_version")
	}
	if err := validateHotspotDNS(c.WiFi.DNS); err != nil {
		return err
	}
	if len(c.WiFi.SSID) == 0 || len(c.WiFi.SSID) > 32 || !utf8.ValidString(c.WiFi.SSID) {
		return errors.New("invalid_wifi_ssid")
	}
	for _, ch := range c.WiFi.SSID {
		if unicode.IsControl(ch) || unicode.Is(unicode.Zl, ch) || unicode.Is(unicode.Zp, ch) {
			return errors.New("invalid_wifi_ssid")
		}
	}
	if c.WiFi.Channel < 1 || c.WiFi.Channel > 11 {
		return errors.New("unsupported_wifi_channel")
	}
	if c.WiFi.Password != "" && (len(c.WiFi.Password) < 8 || !printableASCII(c.WiFi.Password, 63)) {
		return errors.New("invalid_wifi_password")
	}
	client := c.WiFiClient
	if client.Enabled || client.SSID != "" {
		if len(client.SSID) == 0 || len(client.SSID) > 32 || !utf8.ValidString(client.SSID) {
			return errors.New("invalid_wifi_client_ssid")
		}
		for _, ch := range client.SSID {
			if unicode.IsControl(ch) || unicode.Is(unicode.Zl, ch) || unicode.Is(unicode.Zp, ch) {
				return errors.New("invalid_wifi_client_ssid")
			}
		}
	}
	if client.Password != "" && (client.SSID == "" || len(client.Password) < 8 || !printableASCII(client.Password, 63)) {
		return errors.New("invalid_wifi_client_password")
	}
	if !printableASCII(c.Cellular.Username, 64) || !printableASCII(c.Cellular.Password, 128) {
		return errors.New("invalid_cellular_credentials")
	}
	if c.Cellular.ClearPassword && c.Cellular.Password != "" {
		return errors.New("conflicting_password_change")
	}
	if c.Cellular.AutoConfig {
		if c.Cellular.APN != "" {
			return errors.New("automatic_apn_must_be_empty")
		}
	} else {
		if len(c.Cellular.APN) == 0 || len(c.Cellular.APN) > 100 {
			return errors.New("invalid_apn")
		}
		for _, label := range strings.Split(c.Cellular.APN, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return errors.New("invalid_apn")
			}
			for _, ch := range label {
				if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
					return errors.New("invalid_apn")
				}
			}
		}
	}
	return nil
}

func DecodeConfig(r io.Reader) (Config, error) {
	var c Config
	data, err := io.ReadAll(io.LimitReader(r, 16385))
	if err != nil || len(data) > 16384 || !utf8.Valid(data) {
		return c, errors.New("invalid_config_document")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return c, errors.New("invalid_config_document")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return c, errors.New("invalid_config_document")
	}
	return c, c.Validate()
}
