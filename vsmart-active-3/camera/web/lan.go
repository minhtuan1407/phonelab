package main

import (
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const cameraHost = "camera.lab.example.org"
const immichHost = "photo.lab.example.org"

// Only the two exact public names get a Caddy certificate. The numeric
// camera upstream on WireGuard continues using the original private CA.
func lanCertificate(dir string, fallback *tls.Certificate) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		var file string
		switch strings.ToLower(hello.ServerName) {
		case cameraHost:
			file = "camera.pem"
		case immichHost:
			file = "photo.pem"
		default:
			return fallback, nil
		}
		// Each bundle is verified and atomically replaced by receive-tls.
		data, err := boundedFile(filepath.Join(dir, file), 32768)
		if err != nil {
			return nil, err
		}
		cert, err := tls.X509KeyPair(data, data)
		if err != nil {
			return nil, err
		}
		if cert.Leaf == nil || cert.Leaf.VerifyHostname(hello.ServerName) != nil {
			return nil, errors.New("invalid LAN certificate")
		}
		return &cert, nil
	}
}

func immichProxy(upstream *url.URL) http.Handler {
	return &httputil.ReverseProxy{
		ErrorLog:  log.New(io.Discard, "", 0),
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 8},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(upstream)
			p.Out.Host = immichHost
			p.SetXForwarded()
			client, _, _ := net.SplitHostPort(p.In.RemoteAddr)
			p.Out.Header.Set("X-Real-IP", client)
			p.Out.Header.Set("X-Forwarded-Port", "443")
		},
	}
}

func lanHandler(camera, immich http.Handler, lan netip.Prefix) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(strings.TrimSuffix(r.Host, ":443"))
		sni := ""
		if r.TLS != nil {
			sni = strings.ToLower(r.TLS.ServerName)
		}
		if (host == immichHost || host == cameraHost || sni == immichHost || sni == cameraHost) && host != sni {
			http.Error(w, "Misdirected request", http.StatusMisdirectedRequest)
			return
		}
		if host == cameraHost || host == immichHost {
			// The VPN camera listener shares this socket. Never forward another
			// VPN peer to Immich, even with a valid SNI and a forged proxy header.
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			if err != nil || !lan.Contains(peer.Addr().Unmap()) {
				http.Error(w, "Local network required", http.StatusForbidden)
				return
			}
		}
		if host == immichHost {
			// Allow long uploads and downloads without extending camera deadlines.
			c := http.NewResponseController(w)
			deadline := time.Now().Add(time.Hour)
			if c.SetReadDeadline(deadline) != nil || c.SetWriteDeadline(deadline) != nil {
				http.Error(w, "Cannot set transfer deadline", 500)
				return
			}
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			immich.ServeHTTP(w, r)
			return
		}
		camera.ServeHTTP(w, r)
	})
}
