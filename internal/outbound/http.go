// Package outbound defines transport defaults for operator-configured services.
// Never pass an endpoint from a prompt, tool response or public request.
package outbound

import (
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// Endpoint allows plaintext only for a literal loopback IP. Do not carry a
// credential in URL userinfo, a query string or a redirect target.
func Endpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return agent.ErrPolicy
	}
	if u.Scheme == "https" {
		return nil
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && addr.IsLoopback() && u.Scheme == "http" {
		return nil
	}
	return agent.ErrPolicy
}

// Client refuses redirects, environment proxies and unbounded response
// headers. The engine's context may impose an even shorter step deadline.
func Client() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 32 << 10
	transport.MaxConnsPerHost = 16
	transport.IdleConnTimeout = 30 * time.Second
	return &http.Client{Timeout: 10 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
