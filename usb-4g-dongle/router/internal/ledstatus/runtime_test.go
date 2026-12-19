package ledstatus

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"homelab/ufi-router/internal/control"
)

type statusSource struct {
	status control.RouterStatus
	err    error
}

func (s *statusSource) Status(context.Context) (control.RouterStatus, error) { return s.status, s.err }

func TestHelperLossAfterHealthyDoesNotRestartBootGrace(t *testing.T) {
	now := time.Unix(1800000000, 0)
	_, driver := boardFixture(t)
	source := &statusSource{status: readyStatus(now)}
	p := NewPoller(source, func(context.Context) bool { return true }, driver, now)
	first, err := p.Step(context.Background(), now)
	if err != nil || first.Reason != "ready" {
		t.Fatal("fixture did not become ready")
	}
	source.err = errors.New("helper died")
	next, err := p.Step(context.Background(), now.Add(time.Second))
	if err != nil || next.Red != Fast || next.Reason != "helper_unavailable" {
		t.Fatalf("helper loss hidden by boot grace: %+v, %v", next, err)
	}
	source.err = nil
	source.status = readyStatus(now.Add(2 * time.Second))
	next, err = p.Step(context.Background(), now.Add(2*time.Second))
	if err != nil || next.Green != On || next.Red != Off {
		t.Fatal("recovered helper did not restore readiness")
	}
}

func TestInitialHelperWaitHasAFiniteGrace(t *testing.T) {
	now := time.Unix(1800000000, 0)
	_, d := boardFixture(t)
	p := NewPoller(&statusSource{err: errors.New("missing")}, func(context.Context) bool { return false }, d, now)
	initial, err := p.Step(context.Background(), now)
	if err != nil || initial.Reason != "starting" {
		t.Fatal("initial helper wait was not identified")
	}
	later, err := p.Step(context.Background(), now.Add(31*time.Second))
	if err != nil || later.Red != Fast {
		t.Fatal("startup grace did not expire")
	}
}

func TestRestartedWatcherDoesNotPretendTheMachineJustBooted(t *testing.T) {
	now := time.Unix(1800000000, 0)
	_, driver := boardFixture(t)
	p := NewPoller(&statusSource{err: errors.New("missing")}, func(context.Context) bool { return false }, driver, StartedAt(now, "600.25 2000.0\n"))
	state, err := p.Step(context.Background(), now)
	if err != nil || state.Red != Fast {
		t.Fatal("a watcher restart hid the existing helper fault")
	}
	for _, raw := range []string{"", "NaN 2", "-1 2", "100000000000000000000 2"} {
		if now.Sub(StartedAt(now, raw)) < 30*time.Second {
			t.Fatal("invalid uptime granted a startup grace")
		}
	}
}

func TestFreshnessIsCheckedAfterTheHealthRequestsFinish(t *testing.T) {
	now := time.Unix(1800000000, 0)
	_, d := boardFixture(t)
	source := &statusSource{status: readyStatus(now.Add(-15*time.Second + time.Millisecond))}
	p := NewPoller(source, func(context.Context) bool { time.Sleep(3 * time.Millisecond); return true }, d, now.Add(-time.Minute))
	state, err := p.Step(context.Background(), now)
	if err != nil || state.Reason != "status_stale" {
		t.Fatal("health-request latency extended stale observations")
	}
}

func TestProbeRequiresTrustedTLSAndNeverFollowsRedirects(t *testing.T) {
	var method string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { method = r.Method; w.WriteHeader(200) }))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	probe, err := NewHTTPSProbe(ca, server.URL)
	if err != nil || !probe(context.Background()) || method != "HEAD" {
		t.Fatal("trusted bounded HEAD probe failed")
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := NewHTTPSProbe(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), server.URL)
	if err != nil || untrusted(context.Background()) {
		t.Fatal("untrusted server certificate accepted")
	}
	bad, err := NewHTTPSProbe([]byte("invalid CA"), server.URL)
	if err == nil || bad != nil {
		t.Fatal("invalid CA accepted")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if probe(cancelled) {
		t.Fatal("cancelled health check reported success")
	}
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, server.URL, http.StatusFound) }))
	defer redirect.Close()
	redirectCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirect.Certificate().Raw})
	redirectProbe, err := NewHTTPSProbe(redirectCA, redirect.URL)
	if err != nil || redirectProbe(context.Background()) {
		t.Fatal("redirect was accepted as local UI readiness")
	}
}

func TestOnlyOneWriterCanOwnTheLEDLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "writer.lock")
	one, err := AcquireLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if two, err := AcquireLock(path, 0); err == nil {
		two.Close()
		t.Fatal("second writer accepted")
	}
	one.Close()
	three, err := AcquireLock(path, 0)
	if err != nil {
		t.Fatal("released lock was not reusable")
	}
	three.Close()
}
