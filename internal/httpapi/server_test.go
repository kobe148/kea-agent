package httpapi_test

import (
	"crypto/rand"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
	"github.com/kobe148/kea-agent/internal/httpapi"
	"github.com/kobe148/kea-agent/skills"
)

type site struct {
	srv    *httptest.Server
	s      *control.Service
	access *control.Access
	token  string
}

func newSite(t *testing.T) *site {
	t.Helper()
	r, err := skills.Registry(skills.Reconcile(skills.SampleAmounts))
	if err != nil {
		t.Fatal(err)
	}
	a := new(control.Access)
	token := rand.Text()
	err = a.Replace([]control.Account{{Owner: agent.Owner{Tenant: "demo", Actor: "user"}, TokenHash: control.TokenHash(token), Read: []control.Resource{{Skill: "reconcile", Ref: "order-42"}}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := control.Open(t.Context(), filepath.Join(dir, "state.sqlite"), a, agent.Engine{Registry: r})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(httpapi.Handler(s, a))
	srv.Client().Timeout = 3 * time.Second
	t.Cleanup(func() { srv.Close(); s.Close() })
	return &site{srv: srv, s: s, token: token, access: a}
}

func (x *site) do(t *testing.T, path, body, after string) *http.Response {
	t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req, err := http.NewRequestWithContext(t.Context(), method, x.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "ticket")
	if x.token != "" {
		req.Header.Set("Authorization", "Bearer "+x.token)
	}
	if after != "" {
		req.Header.Set("Last-Event-ID", after)
	}
	res, err := x.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func check(t *testing.T, r *http.Response, status int) string {
	t.Helper()
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != status {
		t.Fatalf("HTTP %d, want %d: %s, %v", r.StatusCode, status, b, err)
	}
	return string(b)
}

const request = `{"skill":"reconcile","ref":"order-42"}`
const amendment = `{"version":1,"window":"2026-06-01","reported":400}`

func TestLifecycleHTTP(t *testing.T) {
	x := newSite(t)
	r := x.do(t, "/v1/runs", request, "")
	loc := r.Header.Get("Location")
	if !strings.Contains(check(t, r, 201), `"status":"waiting"`) {
		t.Fatal("expected waiting")
	}
	check(t, x.do(t, "/v1/runs", request, ""), 200)
	check(t, x.do(t, loc+"/input", amendment, ""), 200)
	check(t, x.do(t, loc+"/cancel", `{"version":1}`, ""), 409)
	// Subscribe before processing any tools. A buffered-only implementation
	// deadlocks here and fails the client's timeout.
	stream := x.do(t, loc+"/events", "", "1")
	if stream.Header.Get("Content-Type") != "text/event-stream" || stream.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(stream.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("missing SSE content type")
	}
	for range 3 {
		if ok, err := x.s.WorkOne(t.Context()); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	b := check(t, stream, 200)
	if !strings.HasPrefix(b, "id: 2\n") || strings.Count(b, "event: step.committed") != 3 || strings.Contains(b, "order-42") || strings.Contains(b, x.token) {
		t.Fatal("bad event stream")
	}
	if got := check(t, x.do(t, loc+"/events", "", "22"), 200); !strings.HasPrefix(got, "id: 23\n") || strings.Count(got, "event: ") != 1 {
		t.Fatal(got)
	}
	var run control.Run
	b = check(t, x.do(t, loc, "", ""), 200)
	if json.Unmarshal([]byte(b), &run) != nil || run.Next.Reason != "page_api_gap" {
		t.Fatal(b)
	}
}

func TestRejectUnsafeRequests(t *testing.T) {
	x := newSite(t)
	for _, bad := range []string{
		`{"skill":"reconcile","ref":"x","ref":"order-42"}`, request + "{}",
		`{"skill":"reconcile","ref":"order-42","tenant":"demo"}`,
		request + strings.Repeat(" ", 20<<10),
	} {
		check(t, x.do(t, "/v1/runs", bad, ""), 400)
	}
	check(t, x.do(t, "/v1/runs", strings.Replace(request, "42", "43", 1), ""), 403)
	x.token = ""
	check(t, x.do(t, "/v1/runs", request, ""), 401)
}

func TestRevokedStreamCloses(t *testing.T) {
	x := newSite(t)
	res := x.do(t, "/v1/runs", request, "")
	loc := res.Header.Get("Location")
	check(t, res, 201)
	check(t, x.do(t, loc+"/input", amendment, ""), 200)
	stream := x.do(t, loc+"/events", "", "")
	if err := x.access.Replace(nil); err != nil {
		t.Fatal(err)
	}
	if b := check(t, stream, 200); strings.Contains(b, "access_denied") || strings.Contains(b, "step.claimed") {
		t.Fatal("leak")
	}
	check(t, x.do(t, loc, "", ""), 401)
}

func TestSlowSubscribersCannotStarveCancellation(t *testing.T) {
	x := newSite(t)
	res := x.do(t, "/v1/runs", request, "")
	loc := res.Header.Get("Location")
	check(t, res, 201)
	check(t, x.do(t, loc+"/input", amendment, ""), 200)
	check(t, x.do(t, loc+"/events", "", "200"), 400)
	var streams []*http.Response
	for range 16 {
		stream := x.do(t, loc+"/events", "", "")
		if stream.StatusCode != http.StatusOK {
			t.Fatal(stream.StatusCode)
		}
		streams = append(streams, stream)
		defer stream.Body.Close()
	}
	denied := x.do(t, loc+"/events", "", "")
	if denied.Header.Get("Retry-After") != "1" {
		t.Fatal("no backoff")
	}
	check(t, denied, 429)
	check(t, x.do(t, loc+"/cancel", `{"version":2}`, ""), 200)
	for _, stream := range streams {
		if !strings.Contains(check(t, stream, 200), "run.cancelled") {
			t.Fatal("cancellation not delivered")
		}
	}
}
