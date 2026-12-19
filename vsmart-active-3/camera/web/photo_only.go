package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// The phone forwards ports 80 and 443 to these two listeners. Do not open
// the camera configuration, start its workers or fall back to a numeric site.
func photoOnlyServers(proxy http.Handler, certificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)) (*http.Server, *http.Server) {
	lan := netip.MustParsePrefix("192.168.50.0/24")
	clear := httpServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !lan.Contains(peer.Addr().Unmap()) || !strings.EqualFold(strings.TrimSuffix(r.Host, ":80"), immichHost) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Location", "https://"+immichHost+"/")
		w.WriteHeader(http.StatusSeeOther)
	}))
	secure := httpServer(lanHandler(http.NotFoundHandler(), proxy, lan))
	secure.MaxHeaderBytes = 64 << 10
	secure.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !strings.EqualFold(hello.ServerName, immichHost) {
				return nil, errors.New("unknown site")
			}
			return certificate(hello)
		},
	}
	return clear, secure
}

func servePhotoOnly(ctx context.Context, logger *log.Logger) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	clear, secure := photoOnlyServers(immichProxy(&url.URL{Scheme: "http", Host: "127.0.0.1:2283"}), lanCertificate("/run/camera", nil))
	if _, err := secure.TLSConfig.GetCertificate(&tls.ClientHelloInfo{ServerName: immichHost}); err != nil {
		return errors.New("cannot load local photo certificate")
	}
	plain, err := net.Listen("tcp4", ":18080")
	if err != nil {
		return err
	}
	defer plain.Close()
	encrypted, err := net.Listen("tcp4", ":18443")
	if err != nil {
		return err
	}
	defer encrypted.Close()
	logger.Print("local photo proxy ready")
	return servePair(ctx, stop, clear, secure, plain, encrypted)
}
