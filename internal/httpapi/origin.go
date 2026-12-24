package httpapi

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/kobe148/kea-agent/agent"
)

// listenerOnly binds the console and API to the actual TCP listener. No
// proxy headers, DNS lookups or wildcard ports are trusted. Browser checks
// supplement bearer authentication. A native client can forge headers.
func listenerOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Static console routes replace this with their own restrictive
		// asset policy. API responses never need frames or executable code.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if !ok || !localHost(r.Host, addr) || r.URL.IsAbs() || !localOrigin(r) {
			writeError(w, agent.ErrDenied)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func localHost(host string, addr *net.TCPAddr) bool {
	if addr == nil || !addr.IP.IsLoopback() || addr.Zone != "" || addr.Port < 1 {
		return false
	}
	if host == addr.String() || host == net.JoinHostPort("localhost", strconv.Itoa(addr.Port)) {
		return true
	}
	// Browser origins omit a scheme's default port.
	return addr.Port == 80 && (host == "localhost" || host == strings.TrimSuffix(addr.String(), ":80"))
}

func localOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) > 1 {
		return false
	}
	// Opening the static exercise from the extension is a cross-site
	// top-level navigation in Chrome. No API or iframe gets this exception.
	if r.Method == http.MethodGet && r.URL.EscapedPath() == "/browser-lab" &&
		r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" &&
		(len(origins) == 0 || extensionOrigin.MatchString(origins[0])) {
		return true
	}
	if len(origins) == 1 && origins[0] != "http://"+r.Host {
		// Only the exact tab protocol accepts requests from an extension.
		// Its handler independently requires the per-job KeaTab capability.
		if r.Method != http.MethodPost || !extensionOrigin.MatchString(origins[0]) {
			return false
		}
		switch r.URL.EscapedPath() {
		case "/v1/browser/connect", "/v1/browser/take", "/v1/browser/ack", "/v1/browser/stop":
			return true
		}
		return false
	}
	sites := r.Header.Values("Sec-Fetch-Site")
	return len(sites) == 0 || len(sites) == 1 && (sites[0] == "same-origin" || sites[0] == "none")
}
