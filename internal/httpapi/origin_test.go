package httpapi_test

import (
	"crypto/rand"
	"net/http"
	"strings"
	"testing"
)

// Exercise the real listener. A forged Host or a foreign page is rejected
// even with a valid account, and even on the unauthenticated login page.
func TestLoopbackBoundary(t *testing.T) {
	x := newSite(t)
	ext := "chrome-extension://" + strings.Repeat("a", 32)
	local := strings.TrimPrefix(x.srv.URL, "http://")
	for _, tc := range []struct {
		path, host, origin, site string
		status                   int
	}{
		{"/", local, "", "none", 200},
		{"/", strings.Replace(local, "127.0.0.1", "localhost", 1), "", "", 200},
		{"/", "foreign.example", "", "", 403},
		{"/", "127.0.0.1:1", "", "", 403},
		{"/v1/session", local, x.srv.URL, "same-origin", 200},
		{"/v1/session", local, "", "", 200},
		{"/v1/session", local, "null", "", 403},
		{"/v1/session", local, "http://127.0.0.1:1", "same-site", 403},
		{"/v1/session", local, ext, "cross-site", 403},
		{"/v1/session", local, "", "cross-site", 403},
		{"/v1/session", local, "", "same-site", 403},
		{"/v1/session", local, x.srv.URL, "duplicate", 403},
		{"/v1/session", local, x.srv.URL, "repeated-origin", 403},
	} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", x.srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		req.Header.Set("Authorization", "Bearer "+x.token)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		switch tc.site {
		case "duplicate":
			req.Header.Add("Sec-Fetch-Site", "same-origin")
			req.Header.Add("Sec-Fetch-Site", "cross-site")
		case "repeated-origin":
			req.Header.Add("Origin", tc.origin)
		case "":
		default:
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		res, err := x.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := check(t, res, tc.status)
		if tc.status == 403 && (res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Content-Type-Options") != "nosniff" || strings.Contains(body, x.token)) {
			t.Fatal("unsafe rejection")
		}
	}
}

func TestCrossSiteNavigationIsLimitedToStaticExercise(t *testing.T) {
	x := newSite(t)
	for _, tc := range []struct {
		path, dest string
		want       int
	}{
		{"/browser-lab", "document", 200},
		{"/browser-lab", "iframe", 403},
		{"/v1/session", "document", 403},
		{"/browser-lab/../v1/session", "document", 403},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, x.srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+x.token)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Dest", tc.dest)
		res, err := x.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		check(t, res, tc.want)
	}
}

func TestStrictCommands(t *testing.T) {
	x := newSite(t)
	check(t, x.do(t, "/v1/runs", `{"skill":"reconcile","ref":"order-42","reported":null}`, ""), 400)
	ext := "chrome-extension://" + strings.Repeat("a", 32)
	// A malformed operation is rejected at decoding. A well-formed one
	// still needs a valid, live, single-job capability.
	for _, tc := range []struct {
		op, body string
		status   int
	}{
		{"take", "{}", 400}, {"take", "null", 400}, {"take", `{"index":null}`, 400},
		{"take", `{"index":0,"site":""}`, 400}, {"ack", `{"index":0}`, 400},
		{"ack", `{"observation":{}}`, 400}, {"stop", `{"index":0}`, 400},
		{"connect", `{"site":"local-tab","index":0}`, 400},
		{"take", `{"index":0}`, 403}, {"stop", "{}", 403},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, x.srv.URL+"/v1/browser/"+tc.op, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", ext)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Authorization", "KeaTab "+rand.Text())
		req.Header.Set("Content-Type", "application/json")
		res, err := x.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		check(t, res, tc.status)
	}
}
