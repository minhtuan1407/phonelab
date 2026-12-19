package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// This opt-in applies to the public proxy only. Never cache the decision on
// its pooled upstream connection, which carries requests from different users.
type trustedNetworkAccess struct {
	sync.RWMutex
	nonce string
	ip    netip.Addr
	until time.Time
}

func (s *site) proxyAddress(r *http.Request) netip.Addr {
	if !s.publicCamera(r) {
		return netip.Addr{}
	}
	// The camera Caddy block replaces X-Real-IP with {remote} and generates
	// X-Forwarded-For itself. Require both single values to agree.
	real, forwarded := r.Header.Values("X-Real-IP"), r.Header.Values("X-Forwarded-For")
	if len(real) != 1 || len(forwarded) != 1 {
		return netip.Addr{}
	}
	peer, err := netip.ParseAddrPort(real[0])
	ip := peer.Addr()
	if err != nil || peer.Port() == 0 || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || ip.String() != forwarded[0] {
		return netip.Addr{}
	}
	return ip
}

func (s *site) trustedNetworkViewer(r *http.Request) bool {
	if len(s.viewers) == 0 {
		return false
	}
	ip := s.proxyAddress(r)
	if !ip.IsValid() {
		return false
	}
	s.trustedNetwork.RLock()
	defer s.trustedNetwork.RUnlock()
	return ip == s.trustedNetwork.ip && s.now().Before(s.trustedNetwork.until)
}

// Only the matching round trip from this service can read the observed IP.
// Incoming requests never set or refresh the trusted address.
func (s *site) trustedNetworkCheck(w http.ResponseWriter, r *http.Request) {
	ip := s.proxyAddress(r)
	s.trustedNetwork.RLock()
	nonce := s.trustedNetwork.nonce
	s.trustedNetwork.RUnlock()
	if r.Method != "HEAD" || !ip.IsValid() || nonce == "" || r.Header.Get("X-Camera-Check") != nonce {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("X-Camera-Address", ip.String())
	w.WriteHeader(204)
}

func trustedGateway(enrolled, arp string) bool {
	mac, err := net.ParseMAC(strings.TrimSpace(enrolled))
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return false
	}
	found := false
	for _, line := range strings.Split(arp, "\n") {
		f := strings.Fields(line)
		if len(f) != 6 || f[0] != "192.168.50.1" || f[5] != "wlan0" {
			continue
		}
		if found || f[1] != "0x1" || (f[2] != "0x2" && f[2] != "0x6") || f[3] != mac.String() {
			return false
		}
		found = true
	}
	return found
}

// Connect directly to OCI, avoiding local split DNS. Trust only the camera
// certificate already synchronized to this phone. No cookies or shared secrets.
func (s *site) probeTrustedNetwork(ctx context.Context, dir string) netip.Addr {
	certFile := filepath.Join(dir, "camera.pem")
	pair, err := tls.LoadX509KeyPair(certFile, certFile)
	if err != nil || pair.Leaf == nil {
		return netip.Addr{}
	}
	roots := x509.NewCertPool()
	roots.AddCert(pair.Leaf)
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("192.168.50.55")}}
	t := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", "203.0.113.10:443")
		},
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}
	var random [32]byte
	rand.Read(random[:])
	nonce := hex.EncodeToString(random[:])
	s.trustedNetwork.Lock()
	s.trustedNetwork.nonce = nonce
	s.trustedNetwork.Unlock()
	defer func() { s.trustedNetwork.Lock(); s.trustedNetwork.nonce = ""; s.trustedNetwork.Unlock() }()
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "HEAD", "https://"+cameraHost+"/api/trusted-network-check", nil)
	if err != nil {
		return netip.Addr{}
	}
	req.Header.Set("X-Camera-Check", nonce)
	res, err := t.RoundTrip(req)
	if err != nil {
		return netip.Addr{}
	}
	defer res.Body.Close()
	if res.StatusCode != 204 {
		return netip.Addr{}
	}
	ip, _ := netip.ParseAddr(res.Header.Get("X-Camera-Address"))
	return ip
}

func (s *site) watchTrustedNetwork(ctx context.Context) {
	if !s.cfg.SplitHTTPS || s.devices == nil || len(s.viewers) == 0 || s.cfg.Address != "192.168.50.55" {
		return
	}
	dir := filepath.Dir(s.cfg.Cert)
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		var ip netip.Addr
		enrolled, err := boundedFile(filepath.Join(dir, "trusted-gateway"), 32)
		if err == nil {
			if file, e := os.Open("/proc/net/arp"); e == nil {
				arp, readErr := io.ReadAll(io.LimitReader(file, 65537))
				file.Close()
				if readErr == nil && len(arp) <= 65536 && trustedGateway(string(enrolled), string(arp)) {
					ip = s.probeTrustedNetwork(ctx, dir)
				}
			}
		}
		s.trustedNetwork.Lock()
		s.trustedNetwork.ip = ip
		s.trustedNetwork.until = s.now().Add(45 * time.Second)
		s.trustedNetwork.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
