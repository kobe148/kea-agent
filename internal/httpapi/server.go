// Package httpapi exposes the authenticated task and event APIs. The same
// authorization, version and evidence checks apply to all transports.
package httpapi

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/console"
	"github.com/kobe148/kea-agent/internal/control"
	"github.com/kobe148/kea-agent/internal/strictjson"
)

type api struct {
	requests, streams chan struct{}
	service           *control.Service
	access            *control.Access
}

const deliveryRoute = "POST /v1/triggers/{name}"

type endpoint func(http.ResponseWriter, *http.Request, control.Principal) error

func Handler(s *control.Service, access *control.Access) http.Handler {
	a := api{service: s, access: access, requests: make(chan struct{}, 64), streams: make(chan struct{}, 16)}
	mux := http.NewServeMux()
	console.Mount(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /v1/session", a.auth(a.session))
	mux.HandleFunc("GET /v1/approvals", a.auth(a.offers))
	mux.HandleFunc("GET /v1/runs", a.auth(a.runs))
	mux.HandleFunc("GET /v1/workflows", a.auth(a.workflows))
	mux.HandleFunc(deliveryRoute, a.auth(a.deliver))
	mux.HandleFunc("POST /v1/workflows", a.auth(a.submitWorkflow))
	mux.HandleFunc("GET /v1/workflows/{id}", a.auth(a.workflow))
	mux.HandleFunc("GET /v1/workflows/{id}/artifact", a.auth(a.artifact))
	mux.HandleFunc("POST /v1/workflows/{id}/{command}", a.auth(a.command))
	mux.HandleFunc("POST /v1/runs/{id}/browser", a.auth(a.pair))
	mux.HandleFunc("POST /v1/browser/{op}", a.tab)
	mux.HandleFunc("POST /v1/runs", a.auth(a.submit))
	mux.HandleFunc("GET /v1/runs/{id}", a.auth(a.get))
	mux.HandleFunc("GET /v1/runs/{id}/replay", a.auth(a.replay))
	mux.HandleFunc("GET /v1/metrics", a.auth(a.metrics))
	mux.HandleFunc("GET /v1/approvals/{id}", a.auth(a.offer))
	mux.HandleFunc("POST /v1/approvals/{id}", a.auth(a.resolve))
	mux.HandleFunc("POST /v1/runs/{id}/input", a.auth(a.amend))
	mux.HandleFunc("POST /v1/runs/{id}/cancel", a.auth(a.cancel))
	mux.HandleFunc("GET /v1/runs/{id}/events", a.auth(a.stream))
	return listenerOnly(mux)
}

func (a api) auth(next endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
			unauthorized(w)
			return
		}
		token := strings.TrimPrefix(values[0], "Bearer ")
		var p control.Principal
		var err error
		if r.Pattern == deliveryRoute {
			p, err = a.access.AuthenticateDelivery(token, r.PathValue("name"))
		} else {
			p, err = a.access.Authenticate(token)
		}
		if err != nil {
			unauthorized(w)
			return
		}
		// Bound active application handlers before they can queue on SQLite.
		select {
		case a.requests <- struct{}{}:
			defer func() { <-a.requests }()
		default:
			writeError(w, agent.ErrLimit)
			return
		}
		if err = next(w, r, p); err != nil {
			writeError(w, err)
		}
	}
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	reply(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
}

// Map to a closed vocabulary. Never echo credentials, SQL errors, provider
// text, user messages or tool payloads through an error response.
func writeError(w http.ResponseWriter, err error) {
	code, name := http.StatusInternalServerError, "internal"
	switch {
	case errors.Is(err, agent.ErrInput):
		code, name = 400, "invalid_input"
	case errors.Is(err, agent.ErrDenied):
		code, name = 403, "access_denied"
	case errors.Is(err, control.ErrNotFound):
		code, name = 404, "not_found"
	case errors.Is(err, control.ErrConflict):
		code, name = 409, "conflict"
	case errors.Is(err, agent.ErrLimit):
		code, name = 429, "limit_reached"
		w.Header().Set("Retry-After", "1")
	}
	reply(w, code, map[string]string{"error": name})
}

func reply(w http.ResponseWriter, status int, v any) {
	// Keep structured fields as JSON even if a downstream client embeds
	// a response in a page. The console still renders values as text.
	b, err := json.Marshal(v, jsontext.EscapeForHTML(true))
	if err != nil {
		http.Error(w, "internal", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		return agent.ErrInput
	}
	// v2 rejects duplicate keys and trailing JSON. Unknown fields include
	// attempts to inject a tenant, executor, tool name or arbitrary endpoint.
	body := http.MaxBytesReader(w, r.Body, 16<<10)
	data, err := io.ReadAll(body)
	if err != nil || !strictjson.Decode(data, v) {
		return agent.ErrInput
	}
	return nil
}

func (a api) submit(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 {
		return agent.ErrInput
	}
	var in agent.Input
	if err := decode(w, r, &in); err != nil {
		return err
	}
	run, created, err := a.service.Submit(r.Context(), p, keys[0], in)
	if err != nil {
		return err
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	w.Header().Set("Location", "/v1/runs/"+run.Task.ID)
	reply(w, code, run)
	return nil
}

func (a api) get(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	run, err := a.service.Get(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	reply(w, 200, run)
	return nil
}

func (a api) offer(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	offer, err := a.service.Proposal(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	reply(w, 200, offer)
	return nil
}

func (a api) resolve(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var v control.Vote
	if err := decode(w, r, &v); err != nil {
		return err
	}
	receipt, err := a.service.Resolve(r.Context(), p, r.PathValue("id"), v)
	if err != nil {
		return err
	}
	reply(w, 200, receipt)
	return nil
}

func (a api) replay(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	tr, err := a.service.Replay(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	reply(w, 200, tr)
	return nil
}

func (a api) metrics(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	m, err := a.service.Metrics(r.Context(), p)
	if err != nil {
		return err
	}
	reply(w, 200, m)
	return nil
}

func (a api) amend(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var in control.Amendment
	if err := decode(w, r, &in); err != nil {
		return err
	}
	run, err := a.service.Amend(r.Context(), p, r.PathValue("id"), in)
	if err != nil {
		return err
	}
	reply(w, 200, run)
	return nil
}

func (a api) cancel(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	var in struct {
		Version int64 `json:"version"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	run, err := a.service.Cancel(r.Context(), p, r.PathValue("id"), in.Version)
	if err != nil {
		return err
	}
	reply(w, 200, run)
	return nil
}

// stream tails durable pages until the task reaches a user boundary. Never
// keep a DB connection while writing to the client. If access is revoked
// after HTTP headers have been flushed, close instead of mixing JSON and SSE.
func (a api) stream(w http.ResponseWriter, r *http.Request, p control.Principal) error {
	// Reserve request capacity for cancellation and approval even when all
	// permitted SSE streams are occupied by slow or disconnected clients.
	select {
	case a.streams <- struct{}{}:
		defer func() { <-a.streams }()
	default:
		return agent.ErrLimit
	}
	var after int64
	if ids := r.Header.Values("Last-Event-ID"); len(ids) > 0 {
		n, err := strconv.ParseInt(ids[0], 10, 64)
		if len(ids) != 1 || err != nil || n < 0 {
			return agent.ErrInput
		}
		after = n
	}
	id := r.PathValue("id")
	rc := http.NewResponseController(w)
	started := false
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		page, status, err := a.service.Events(r.Context(), p, id, after)
		if err != nil {
			if started {
				return nil
			}
			return err
		}
		if !started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			started = true
		}
		if err := rc.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return nil
		}
		for _, rec := range page {
			data, err := json.Marshal(rec, jsontext.EscapeForHTML(true))
			if err != nil {
				return nil
			}
			if _, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", rec.Seq, rec.Event.Kind, data); err != nil {
				return nil
			}
			after = rec.Seq
		}
		if err = rc.Flush(); err != nil {
			return nil
		}
		if len(page) == 64 {
			continue
		}
		if status != agent.Ready || r.Method == http.MethodHead {
			return nil
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-ticker.C:
		}
	}
}
