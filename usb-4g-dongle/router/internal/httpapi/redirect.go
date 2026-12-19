package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// HTTPSRedirect provides a plaintext entry point without exposing the API or
// issuing sessions over HTTP. Local router names and unicast IPs are accepted.
func HTTPSRedirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Open the dashboard using HTTPS.", http.StatusMethodNotAllowed)
		return
	}
	host := r.Host
	if strings.Contains(host, ":") {
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		} else {
			http.Error(w, "Invalid local address.", http.StatusBadRequest)
			return
		}
	}
	if address, err := netip.ParseAddr(host); err == nil {
		if !address.IsGlobalUnicast() && !address.IsLoopback() {
			http.Error(w, "Invalid local address.", http.StatusBadRequest)
			return
		}
		if address.Is6() {
			host = "[" + address.String() + "]"
		}
	} else if host != "example-router.local" && host != "localhost" {
		http.Error(w, "Invalid local address.", http.StatusBadRequest)
		return
	}
	target := url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
}
