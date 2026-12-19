package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"homelab/ufi-router/internal/platform"
)

type ConnectionProbe struct {
	State  string    `json:"state"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}
type ConnectionReport struct {
	ClockSynced  bool            `json:"clock_synced"`
	ID           string          `json:"id"`
	Uplink       string          `json:"uplink"`
	Hotspot      ConnectionProbe `json:"hotspot"`
	DNS          ConnectionProbe `json:"dns"`
	HTTPS        ConnectionProbe `json:"https"`
	At           time.Time       `json:"at"`
	Detail       string          `json:"detail"`
	Explanation  string          `json:"explanation,omitempty"`
	ExplainError string          `json:"explain_error,omitempty"`
}
type connectionRoute struct{ device, source, gateway string }

var errNoTravelRoute = errors.New("no route")

func travelRoute(ctx context.Context) (connectionRoute, error) {
	cmd := exec.CommandContext(ctx, "/sbin/ip", "-j", "-4", "route", "get", "192.0.2.80")
	cmd.Env = []string{"LC_ALL=C"}
	b, e := cmd.Output()
	if e != nil {
		var exit *exec.ExitError
		if errors.As(e, &exit) && strings.Contains(string(exit.Stderr), "Network is unreachable") {
			return connectionRoute{}, errNoTravelRoute
		}
		return connectionRoute{}, e
	}
	var rows []struct{ Dev, Prefsrc, Gateway string }
	if json.Unmarshal(b, &rows) != nil || len(rows) != 1 || rows[0].Dev == "" || net.ParseIP(rows[0].Prefsrc).To4() == nil {
		return connectionRoute{}, errors.New("route unavailable")
	}
	v := rows[0]
	return connectionRoute{v.Dev, v.Prefsrc, v.Gateway}, nil
}
func travelDNS(ctx context.Context, gateway string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var contacted atomic.Bool
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if gateway != "" {
			address = net.JoinHostPort(gateway, "53")
		}
		var d net.Dialer
		conn, err := d.DialContext(ctx, network, address)
		if err == nil {
			contacted.Store(true)
		}
		return conn, err
	}}
	ips, err := resolver.LookupNetIP(ctx, "ip4", "example.com.")
	return err == nil && len(ips) > 0 && contacted.Load()
}
func travelHTTPS(ctx context.Context, r connectionRoute) bool {
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(r.source)}, Control: func(_, _ string, c syscall.RawConn) error {
		var bind error
		e := c.Control(func(fd uintptr) {
			bind = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, r.device)
		})
		if e != nil {
			return e
		}
		return bind
	}}
	tr := &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 8192}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: travelNoRedirect}
	return verifyTravelHTTPS(ctx, &client)
}
func verifyTravelHTTPS(ctx context.Context, client *http.Client) bool {
	req, e := http.NewRequestWithContext(ctx, "GET", "https://192.0.2.80/cdn-cgi/trace", nil)
	if e != nil {
		return false
	}
	res, e := client.Do(req)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 2049))
	return e == nil && res.StatusCode == 200 && len(b) <= 2048 && strings.Contains("\n"+string(b)+"\n", "\nh=192.0.2.80\n")
}
func travelNoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
func CheckConnection(ctx context.Context, snap platform.Snapshot) ConnectionReport {
	return checkConnection(ctx, snap, travelRoute, travelDNS, travelHTTPS)
}
func checkConnection(ctx context.Context, s platform.Snapshot, route func(context.Context) (connectionRoute, error), dns func(context.Context, string) bool, https func(context.Context, connectionRoute) bool) ConnectionReport {
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	probe := func(state, detail string) ConnectionProbe { return ConnectionProbe{state, detail, time.Now().UTC()} }
	r := ConnectionReport{At: time.Now().UTC(), ClockSynced: s.ClockSynced && !s.Stale, Uplink: "unknown", Hotspot: probe("unknown", "Hotspot observation unavailable."), DNS: probe("skipped", "No observed hotspot DNS address."), HTTPS: probe("skipped", "No usable route to the HTTPS target.")}
	gateway := ""
	testDNS := true
	if !s.WithAge(r.At).Stale && !s.Stale {
		switch s.WiFi.Mode {
		case "AP":
			for _, v := range s.WiFi.IPv4Addresses {
				a, e := netip.ParseAddr(v)
				if e == nil && a.Is4() && a.IsGlobalUnicast() {
					gateway = v
					break
				}
			}
			if s.WiFi.State == "unknown" || s.Unavailable["wifi_address"] != "" {
				r.Hotspot = probe("unknown", "Hotspot state or address could not be observed.")
			} else if gateway != "" && (s.WiFi.State == "connected" || s.WiFi.State == "connected (externally)") {
				r.Hotspot = probe("pass", "Hotspot is active with a local IPv4 address.")
			} else {
				r.Hotspot = probe("fail", "Hotspot has no active connection or observed IPv4 address.")
			}
			testDNS = gateway != ""
		case "managed":
			r.Hotspot = probe("skipped", "Wi-Fi is in client mode. The hotspot is off.")
		default:
			testDNS = false
		}
		r.Hotspot.At = s.ObservedAt
	} else {
		testDNS = false
	}
	before, e := route(ctx)
	if testDNS {
		scope := "The router resolver"
		if gateway != "" {
			scope = "The hotspot gateway resolver"
		}
		if dns(ctx, gateway) {
			r.DNS = probe("pass", scope+" resolved the test name.")
		} else {
			r.DNS = probe("fail", scope+" did not resolve the test name.")
		}
	}
	if e != nil {
		if errors.Is(e, errNoTravelRoute) {
			r.Uplink = "none"
			r.Detail = "No IPv4 route to the test target."
		} else {
			r.Detail = "Could not observe the IPv4 route."
		}
		return r
	}
	switch {
	case before.device == "wlan0":
		r.Uplink = "wifi"
	case strings.HasPrefix(before.device, "wwan"), strings.HasPrefix(before.device, "rmnet"):
		r.Uplink = "cellular"
	default:
		r.Uplink = "other"
	}
	if https(ctx, before) {
		r.HTTPS = probe("pass", "The HTTPS target returned its expected response.")
	} else {
		r.HTTPS = probe("fail", "Could not verify the HTTPS target on this uplink.")
	}
	after, e := route(ctx)
	if e != nil || before != after {
		r.Uplink = "unknown"
		r.HTTPS = probe("unknown", "The route changed or became unavailable during the check.")
		r.Detail = r.HTTPS.Detail
	}
	return r
}
