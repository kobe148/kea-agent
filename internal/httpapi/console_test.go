package httpapi_test

import (
	"strings"
	"testing"
)

func TestConsoleOnlyServesItsAssets(t *testing.T) {
	site := newSite(t)
	token := site.token
	site.token = ""
	for _, path := range []string{"/", "/ui.js", "/app.js", "/app.css", "/kea.png"} {
		res := site.do(t, path, "", "")
		body := check(t, res, 200)
		if strings.Contains(body, token) || res.Header.Get("Cache-Control") != "no-store" ||
			!strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			!strings.Contains(res.Header.Get("Content-Security-Policy"), "connect-src 'self'") {
			t.Fatal("unsafe asset", path)
		}
	}
	for _, path := range []string{"/owner.token", "/access.local.json", "/runtime.local.json", "/kea.sqlite", "/artifacts/source.go"} {
		check(t, site.do(t, path, "", ""), 404)
	}
	for _, path := range []string{"/v1/session", "/v1/runs", "/v1/approvals", "/v1/workflows", "/v1/metrics"} {
		check(t, site.do(t, path, "", ""), 401)
		site.token = token
		body := check(t, site.do(t, path, "", ""), 200)
		if strings.Contains(body, token) || strings.Contains(body, "token_sha256") {
			t.Fatal("credential exposed")
		}
		site.token = ""
	}
}
