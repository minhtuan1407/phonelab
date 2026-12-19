package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func httpServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, MaxHeaderBytes: 8 << 10, ReadHeaderTimeout: 4 * time.Second,
		ReadTimeout: 8 * time.Second, WriteTimeout: 16 * time.Second, IdleTimeout: 35 * time.Second,
		// net/http's default error log can include remote addresses from malformed requests.
		ErrorLog: log.New(io.Discard, "", 0),
	}
}

func serve(ctx context.Context, cfg config, logger *log.Logger) error {
	s, err := newSite(cfg)
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(s.cfg.Cert, s.cfg.Key)
	if err != nil {
		return errors.New("cannot load camera TLS certificate and key")
	}
	httpsLn, err := net.Listen("tcp4", net.JoinHostPort(s.cfg.ListenAddress, strconv.Itoa(s.cfg.HTTPSPort)))
	if err != nil {
		return errors.New("cannot open camera HTTPS listener")
	}
	defer httpsLn.Close()
	httpLn, err := net.Listen("tcp4", net.JoinHostPort(s.cfg.ListenAddress, strconv.Itoa(s.cfg.HTTPPort)))
	if err != nil {
		return errors.New("cannot open camera HTTP redirect listener")
	}
	defer httpLn.Close()
	return serveListeners(ctx, s, cert, httpLn, httpsLn, logger)
}

func serveListeners(ctx context.Context, s *site, cert tls.Certificate, httpLn, httpsLn net.Listener, logger *log.Logger) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	clear := httpServer(http.HandlerFunc(s.redirectHTTP))
	secure := httpServer(s)
	secure.ConnContext = func(ctx context.Context, _ net.Conn) context.Context { return withDeviceConnection(ctx) }
	clear.BaseContext = func(net.Listener) context.Context { return ctx }
	secure.BaseContext = clear.BaseContext
	secure.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if s.cfg.SplitHTTPS {
		secure.TLSConfig.GetCertificate = lanCertificate(filepath.Dir(s.cfg.Cert), &cert)
		secure.Handler = lanHandler(s, immichProxy(&url.URL{Scheme: "http", Host: "127.0.0.1:2283"}), netip.MustParsePrefix("192.168.50.0/24"))
		secure.MaxHeaderBytes = 64 << 10
	}
	// Never offer shared-address access unless the operator opts in explicitly.
	if os.Getenv("CAMERA_TRUST_SHARED_IP") == "1" {
		go s.watchTrustedNetwork(ctx)
	}
	monitorStopped := make(chan struct{})
	go func() { defer close(monitorStopped); s.monitor(ctx, logger) }()
	logger.Print("camera web started, HTTP redirect and HTTPS listeners ready")
	err := servePair(ctx, stop, clear, secure, httpLn, httpsLn)
	<-monitorStopped
	return err
}

func servePair(ctx context.Context, stop context.CancelFunc, clear, secure *http.Server, httpLn, httpsLn net.Listener) error {
	stopped := make(chan error, 2)
	go func() { stopped <- clear.Serve(httpLn) }()
	go func() { stopped <- secure.ServeTLS(httpsLn, "", "") }()
	var err error
	select {
	case <-ctx.Done():
	case <-stopped:
		err = errors.New("camera web listener stopped unexpectedly")
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	clear.Shutdown(shutdown)
	secure.Shutdown(shutdown)
	return err
}

func main() {
	path := flag.String("config", "", "camera web JSON configuration")
	photoOnly := flag.Bool("photo-only", false, "serve local Immich HTTPS only")
	flag.Parse()
	logger := log.New(os.Stdout, "", log.Ldate|log.Ltime|log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var err error
	if *photoOnly {
		err = servePhotoOnly(ctx, logger)
	} else {
		var cfg config
		cfg, err = readConfig(*path)
		if err == nil {
			err = serve(ctx, cfg, logger)
		}
	}
	stop()
	if err != nil {
		logger.Print(err)
		os.Exit(1)
	}
}
