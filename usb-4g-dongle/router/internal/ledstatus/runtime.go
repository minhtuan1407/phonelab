package ledstatus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"homelab/ufi-router/internal/control"
)

type StatusReader interface {
	Status(context.Context) (control.RouterStatus, error)
}
type Sink interface{ Apply(State) error }

type Poller struct {
	source     StatusReader
	probe      func(context.Context) bool
	sink       Sink
	started    time.Time
	wasHealthy bool
}

// Startup grace belongs to the machine's boot, not to watcher respawns.
// An unreadable or invalid uptime must not hide an already existing fault.
func StartedAt(now time.Time, uptime string) time.Time {
	fields := strings.Fields(uptime)
	if len(fields) > 0 {
		elapsed, err := time.ParseDuration(fields[0] + "s")
		if err == nil && elapsed >= 0 {
			return now.Add(-elapsed)
		}
	}
	return now.Add(-time.Minute)
}

func NewPoller(source StatusReader, probe func(context.Context) bool, sink Sink, started time.Time) *Poller {
	return &Poller{source: source, probe: probe, sink: sink, started: started}
}

func (p *Poller) Step(ctx context.Context, now time.Time) (State, error) {
	startedRead := time.Now()
	read, cancel := context.WithTimeout(ctx, time.Second)
	status, err := p.source.Status(read)
	cancel()
	uiReady := false
	if err == nil {
		check, done := context.WithTimeout(ctx, time.Second)
		uiReady = p.probe(check)
		done()
	}
	// Include request latency: a cached sample can expire during a TLS check.
	now = now.Add(time.Since(startedRead))
	state := Select(Input{Status: status, HelperError: err, UIReady: uiReady, Now: now, Starting: !p.wasHealthy && now.Sub(p.started) < 30*time.Second})
	if state.Reason == "ready" || state.Reason == "working" {
		p.wasHealthy = true
	}
	return state, p.sink.Apply(state)
}

func NewHTTPSProbe(ca []byte, address string) (func(context.Context) bool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid_local_ca")
	}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, MaxIdleConnsPerHost: 1, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context) bool {
		request, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
		if err != nil {
			return false
		}
		response, err := client.Do(request)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, nil
}

func AcquireLock(path string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			f.Close()
			return nil, err
		}
		if wait <= 0 || !time.Now().Before(deadline) {
			f.Close()
			return nil, errors.New("status_lights_already_owned")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
