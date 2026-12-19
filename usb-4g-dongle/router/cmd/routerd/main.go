package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homelab/ufi-router/internal/control"
	"homelab/ufi-router/internal/httpapi"
	"homelab/ufi-router/internal/platform"
	"homelab/ufi-router/internal/telnyxkey"
	"homelab/ufi-router/internal/terminal"
	dashboard "homelab/ufi-router/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func hardware() error {
	compatible, err := os.ReadFile("/proc/device-tree/compatible")
	if err != nil || !strings.Contains(string(compatible), "thwc,ufi001c") {
		return errors.New("unsupported hardware; refusing native router commands")
	}
	return nil
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: routerd probe|helper|web|status|hash-password|leds|management-addresses")
	}
	switch os.Args[1] {
	case "management-addresses":
		if os.Geteuid() != 0 {
			return errors.New("management addresses require root")
		}
		if err := hardware(); err != nil {
			return err
		}
		clear := len(os.Args) == 3 && os.Args[2] == "clear"
		if len(os.Args) != 2 && !clear {
			return errors.New("invalid management address arguments")
		}
		return platform.SyncWiFiManagement(context.Background(), clear)
	case "leds":
		return leds(os.Args[2:])
	case "terminal-helper":
		return terminalHelper(os.Args[2:])
	case "hash-password":
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 130))
		if err != nil {
			return errors.New("cannot read private input")
		}
		password := strings.TrimSuffix(string(data), "\n")
		credential, err := httpapi.HashPassword(password)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(credential)
	case "probe":
		if err := hardware(); err != nil {
			return err
		}
		return probe()
	case "helper":
		return helper(os.Args[2:])
	case "web":
		return web(os.Args[2:])
	case "status":
		status, err := control.NewUnixController("/run/ufi-router-control/control.sock").Status(context.Background())
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(status)
	default:
		return errors.New("unknown routerd mode")
	}
}

func probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	b := control.NewNetworkBackend("/etc/NetworkManager/system-connections", platform.NewExecRunner())
	out := map[string]any{"board": "UFI003_MB_V02", "stored_config_valid": false, "controller_readback_verified": false}
	snapshot, err := b.Snapshot(ctx)
	if err == nil {
		out["stored_config_valid"] = true
		out["settings"] = snapshot.Config.Public()
		err = b.Verify(ctx, snapshot.Config)
		if err == nil {
			out["controller_readback_verified"] = true
		}
	}
	if err != nil {
		out["error_code"] = err.Error()
	}
	out["status"] = platform.NewCollector("/", platform.NewExecRunner()).Collect(ctx).WithAge(time.Now())
	if e := json.NewEncoder(os.Stdout).Encode(out); e != nil {
		return e
	}
	return err
}

func helper(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("helper requires its privileged systemd service")
	}
	if err := hardware(); err != nil {
		return err
	}
	flags := flag.NewFlagSet("helper", flag.ContinueOnError)
	socket := flags.String("socket", "/run/ufi-router-control/control.sock", "local control socket")
	state := flags.String("state-dir", "/var/lib/ufi-router-control", "private transaction state")
	webUser := flags.String("web-user", "ufi-router", "authorized unprivileged service user")
	if err := flags.Parse(args); err != nil {
		return err
	}
	account, err := user.Lookup(*webUser)
	if err != nil {
		return errors.New("web service account is unavailable")
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		return errors.New("invalid web service uid")
	}
	runner := platform.NewExecRunner()
	backend := control.NewNetworkBackend("/etc/NetworkManager/system-connections", runner)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	manager := control.NewManager(backend, control.NewFileStore(*state), nil)
	service := control.NewService(control.ServiceOptions{Backend: backend, Runner: runner, Source: platform.NewCollector("/", runner), Manager: manager, Allowance: control.NewAllowanceTracker(*state + "/allowance.json"), Telnyx: control.NewTravelTelnyx(telnyxkey.Read("/etc/zeroclaw/telnyx.env"))})
	if err = service.Start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "settings recovery remains required; native mutations are blocked")
	}
	defer service.Close()
	return control.ServeUnix(ctx, *socket, uint32(uid), service)
}

type webCredentials struct {
	Username   string             `json:"username"`
	Credential httpapi.Credential `json:"credential"`
}

func web(args []string) error {
	if os.Geteuid() == 0 {
		return errors.New("web service must use its unprivileged account")
	}
	flags := flag.NewFlagSet("web", flag.ContinueOnError)
	socket := flags.String("socket", "/run/ufi-router-control/control.sock", "local control socket")
	listen := flags.String("listen", "[::]:8443", "HTTPS address")
	httpListen := flags.String("http-listen", "[::]:8080", "HTTP to HTTPS redirect address")
	terminalSocket := flags.String("terminal-socket", "/run/ufi-router-terminal/terminal.sock", "private terminal broker socket")
	auth := flags.String("auth", "/etc/ufi-router/auth.json", "private authentication hash")
	cert := flags.String("cert", "/etc/ufi-router/tls/server.crt", "local server certificate")
	key := flags.String("key", "/etc/ufi-router/tls/server.key", "private TLS key")
	if err := flags.Parse(args); err != nil {
		return err
	}
	info, err := os.Lstat(*auth)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0007 != 0 || info.Size() > 4096 {
		return errors.New("unsafe or unavailable authentication file")
	}
	f, err := os.Open(*auth)
	if err != nil {
		return errors.New("authentication file unavailable")
	}
	defer f.Close()
	decoder := json.NewDecoder(io.LimitReader(f, 4097))
	decoder.DisallowUnknownFields()
	var credentials webCredentials
	if decoder.Decode(&credentials) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid authentication file")
	}
	handler, err := httpapi.New(httpapi.Config{Username: credentials.Username, Credential: credentials.Credential, Controller: control.NewUnixController(*socket), Assets: dashboard.Assets, OpenTerminal: func(ctx context.Context, size terminal.Size) (terminal.Session, error) {
		return terminal.Dial(ctx, *terminalSocket, size)
	}})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	redirect := &http.Server{Addr: *httpListen, Handler: http.HandlerFunc(httpapi.HTTPSRedirect), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	defer server.Close()
	defer redirect.Close()
	finished := make(chan error, 2)
	go func() {
		finished <- server.ListenAndServeTLS(*cert, *key)
	}()
	go func() {
		finished <- redirect.ListenAndServe()
	}()
	select {
	case err = <-finished:
	case <-ctx.Done():
		err = nil
	}
	deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(deadline)
	redirect.Shutdown(deadline)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
