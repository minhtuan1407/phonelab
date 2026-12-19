package control

import (
	"context"
	"homelab/ufi-router/internal/platform"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTravelChangedRoute(t *testing.T) {
	r := connectionRoute{"wwan0", "192.0.2.2", "192.0.2.1"}
	calls := 0
	route := func(context.Context) (connectionRoute, error) {
		calls++
		if calls == 2 {
			r.device = "wlan0"
		}
		return r, nil
	}
	s := platform.Snapshot{ObservedAt: time.Now(), WiFi: platform.WiFiStatus{Mode: "AP", State: "connected", IPv4Addresses: []string{"10.42.0.1"}}}
	rep := checkConnection(context.Background(), s, route, func(_ context.Context, g string) bool {
		if g != "10.42.0.1" {
			t.Fatal(g)
		}
		return true
	}, func(context.Context, connectionRoute) bool { return true })
	if rep.Hotspot.State != "pass" || rep.DNS.State != "pass" || rep.HTTPS.State != "unknown" || rep.Uplink != "unknown" {
		t.Fatal(rep)
	}
}

func TestTravelChecksIndependentOfRoute(t *testing.T) {
	for _, tc := range []struct {
		mode            string
		routeErr        error
		uplink, hotspot string
		gateway         string
	}{
		{"managed", errNoTravelRoute, "none", "skipped", ""},
		{"AP", context.DeadlineExceeded, "unknown", "pass", "10.42.0.1"},
	} {
		s := platform.Snapshot{ObservedAt: time.Now(), WiFi: platform.WiFiStatus{Mode: tc.mode, State: "connected", IPv4Addresses: []string{"10.42.0.1"}}}
		rep := checkConnection(context.Background(), s, func(context.Context) (connectionRoute, error) { return connectionRoute{}, tc.routeErr }, func(_ context.Context, g string) bool {
			if g != tc.gateway {
				t.Fatal(g)
			}
			return true
		}, func(context.Context, connectionRoute) bool { t.Fatal("unexpected HTTPS"); return false })
		if rep.Uplink != tc.uplink || rep.Hotspot.State != tc.hotspot || rep.DNS.State != "pass" || rep.HTTPS.State != "skipped" {
			t.Fatal(rep)
		}
	}
}

func TestTravelHTTPSRequiresExpectedBody(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{200, "h=192.0.2.80\n", true}, {200, "Sign into Wi-Fi.", false}, {200, "h=192.0.2.80\n" + strings.Repeat("x", 2048), false}, {302, "h=192.0.2.80\n", false},
	} {
		calls := 0
		client := http.Client{CheckRedirect: travelNoRedirect, Transport: travelRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://192.0.2.80/cdn-cgi/trace" {
				t.Fatal(r.URL)
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": []string{"https://other.invalid"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		if got := verifyTravelHTTPS(context.Background(), &client); got != tc.ok || calls != 1 {
			t.Fatal(tc.status, got, calls)
		}
	}
}
