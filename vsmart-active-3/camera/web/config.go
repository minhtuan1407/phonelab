package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var cameraDNSName = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

type viewerConfig struct {
	Username     string `json:"username"`
	Salt         string `json:"salt"`
	PasswordHash string `json:"passwordHash"`
}

type config struct {
	Viewers            []viewerConfig `json:"viewers,omitempty"`
	SplitHTTPS         bool           `json:"splitHTTPS,omitempty"`
	Address            string         `json:"address"`
	VPNAddress         string         `json:"vpnAddress,omitempty"`
	DNSName            string         `json:"dnsName,omitempty"`
	ListenAddress      string         `json:"listenAddress"`
	HTTPPort           int            `json:"httpPort"`
	HTTPSPort          int            `json:"httpsPort"`
	Username           string         `json:"username"`
	Salt               string         `json:"salt"`
	PasswordHash       string         `json:"passwordHash"`
	ViewerUsername     string         `json:"viewerUsername"`
	ViewerSalt         string         `json:"viewerSalt"`
	ViewerPasswordHash string         `json:"viewerPasswordHash"`
	Iterations         int            `json:"iterations"`
	Cert               string         `json:"cert"`
	Key                string         `json:"key"`
	BridgeAddress      string         `json:"bridgeAddress"`
	BridgeTokenFile    string         `json:"bridgeTokenFile"`
	DeviceAccess       bool           `json:"deviceAccess,omitempty"`
	SettingsFile       string         `json:"settingsFile"`
}

func boundedFile(path string, maximum int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maximum+1))
	if int64(len(data)) > maximum {
		return nil, errors.New("file exceeds its size limit")
	}
	return data, err
}

func decodeObject(data []byte, target any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected data after JSON object")
	}
	return nil
}

func readConfig(path string) (config, error) {
	data, err := boundedFile(path, 16<<10)
	if err != nil {
		return config{}, errors.New("cannot read camera web configuration")
	}
	cfg := config{HTTPPort: 80, HTTPSPort: 443}
	if err := decodeObject(data, &cfg); err != nil {
		return config{}, errors.New("invalid camera web configuration")
	}
	if cfg.HTTPPort == 0 || cfg.HTTPSPort == 0 {
		return config{}, errors.New("invalid camera listener ports")
	}
	return cfg, nil
}

func privateIPv4(address string) bool {
	ip, err := netip.ParseAddr(address)
	return err == nil && ip.Is4() && ip.IsPrivate()
}

func (cfg *config) prepare() error {
	if !privateIPv4(cfg.Address) || (cfg.VPNAddress != "" && !privateIPv4(cfg.VPNAddress)) {
		return errors.New("camera addresses must be private IPv4 addresses")
	}
	if cfg.DNSName != "" {
		if len(cfg.DNSName) > 253 || !cameraDNSName.MatchString(cfg.DNSName) {
			return errors.New("invalid camera DNS name")
		}
		cfg.DNSName = strings.ToLower(cfg.DNSName)
	}
	if cfg.SplitHTTPS && cfg.DNSName != cameraHost {
		return errors.New("invalid split HTTPS camera name")
	}
	if cfg.ListenAddress == "" {
		cfg.ListenAddress = cfg.Address
	}
	ip, err := netip.ParseAddr(cfg.ListenAddress)
	if err != nil || !ip.Is4() || (!ip.IsUnspecified() && !ip.IsPrivate() && !ip.IsLoopback()) {
		return errors.New("invalid IPv4 listener address")
	}
	if cfg.HTTPPort == 0 {
		cfg.HTTPPort = 80
	}
	if cfg.HTTPSPort == 0 {
		cfg.HTTPSPort = 443
	}
	if cfg.HTTPPort < 1 || cfg.HTTPPort > 65535 || cfg.HTTPSPort < 1 || cfg.HTTPSPort > 65535 || cfg.HTTPPort == cfg.HTTPSPort {
		return errors.New("invalid camera listener ports")
	}
	if cfg.Iterations < 210000 || cfg.Iterations > 2000000 {
		return errors.New("invalid camera login configuration")
	}
	if !filepath.IsAbs(cfg.Cert) || !filepath.IsAbs(cfg.Key) || !filepath.IsAbs(cfg.SettingsFile) ||
		!filepath.IsAbs(cfg.BridgeTokenFile) {
		return errors.New("camera paths must be absolute")
	}
	host, port, err := net.SplitHostPort(cfg.BridgeAddress)
	bridgeIP, ipErr := netip.ParseAddr(host)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || ipErr != nil || !bridgeIP.Is4() || (!bridgeIP.IsLoopback() && host != "10.0.2.2") ||
		portErr != nil || portNumber < 1 || portNumber > 65535 {
		return errors.New("invalid private Android bridge address")
	}
	return nil
}

type account struct {
	username   string
	salt, hash []byte
}

func verifier(username, saltText, hashText string) (*account, error) {
	salt, saltErr := hex.DecodeString(saltText)
	hash, hashErr := hex.DecodeString(hashText)
	if username == "" || len(username) > 128 || strings.TrimSpace(username) != username ||
		saltErr != nil || len(salt) < 16 || len(salt) > 64 || hashErr != nil || len(hash) != 32 {
		return nil, errors.New("invalid camera login verifier")
	}
	return &account{username: username, salt: salt, hash: hash}, nil
}

func newSite(cfg config) (*site, error) {
	if err := cfg.prepare(); err != nil {
		return nil, err
	}
	admin, err := verifier(cfg.Username, cfg.Salt, cfg.PasswordHash)
	if err != nil {
		return nil, err
	}
	// Existing single-viewer configurations remain valid. A new list
	// replaces the shared login, so never silently accept both formats.
	entries := cfg.Viewers
	if cfg.ViewerUsername != "" || cfg.ViewerSalt != "" || cfg.ViewerPasswordHash != "" {
		if entries != nil {
			return nil, errors.New("ambiguous camera viewer configuration")
		}
		entries = []viewerConfig{{cfg.ViewerUsername, cfg.ViewerSalt, cfg.ViewerPasswordHash}}
	}
	names := map[string]bool{admin.username: true}
	var viewers []*account
	for _, entry := range entries {
		v, err := verifier(entry.Username, entry.Salt, entry.PasswordHash)
		if err != nil {
			return nil, err
		}
		if names[v.username] {
			return nil, errors.New("camera accounts require different usernames")
		}
		names[v.username] = true
		viewers = append(viewers, v)
	}
	data, err := boundedFile(cfg.BridgeTokenFile, 66)
	token := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	proof, decodeErr := hex.DecodeString(token)
	if err != nil || decodeErr != nil || len(proof) != 32 || strings.ToLower(token) != token {
		return nil, errors.New("invalid private Android bridge token")
	}
	desired, err := readSettings(cfg.SettingsFile)
	if err != nil {
		return nil, err
	}
	var devices *cameraBridge
	if cfg.DeviceAccess {
		host, _, _ := net.SplitHostPort(cfg.BridgeAddress) // validated in prepare
		devices = &cameraBridge{address: net.JoinHostPort(host, "18766"), token: token, inFlight: make(chan struct{}, 4)}
	}
	s := &site{
		cfg: cfg, admin: admin, viewers: viewers, now: time.Now, desired: desired,
		bridge:   cameraBridge{address: cfg.BridgeAddress, token: token, inFlight: make(chan struct{}, 4), audioWaiters: make(chan struct{}, 4)},
		devices:  devices,
		sessions: make(map[[32]byte]session), attempts: make(map[string]loginWindow),
		loginWorkers: make(chan struct{}, 2),
		audioReaders: make(chan struct{}, 3),
	}
	s.restoreLogins()
	return s, nil
}
