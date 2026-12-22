package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestConfiguredProviderUsesHTTPThenFallback(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer local-example" {
			t.Error("missing authorization")
		}
		if r.URL.Path == "/primary" {
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"tool\":\"page\"}"}}]}`)
	}))
	defer upstream.Close()
	t.Setenv("KEA_TEST_TOKEN", "local-example")
	var cfg RuntimeConfig
	for _, path := range []string{"/primary", "/backup"} {
		cfg.Models = append(cfg.Models, ModelRoute{Endpoint: Endpoint{URL: upstream.URL + path, TokenEnv: "KEA_TEST_TOKEN"}, Model: "local", Parallel: 1, PerSecond: 10, TimeoutMS: 1500})
	}
	writeConfig(t, dir, cfg)
	e, err := buildEngine(dir)
	if err != nil {
		t.Fatal(err)
	}
	task, err := e.Registry.Start("id", agent.Owner{Tenant: "demo", Actor: "local"}, agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))})
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	got, err := e.Run(t.Context(), task, func(_ context.Context, ev agent.Event) error { attempts += ev.Attempts; return nil })
	if err != nil || got.Next.Reason != "page_api_gap" || got.Task.Steps[0].Fact.Tool != "page" || calls.Load() != 2 || attempts != 2 {
		t.Fatal(got, err, calls.Load(), attempts)
	}
}

func writeConfig(t *testing.T, dir string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "runtime.local.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFailClosedConfig(t *testing.T) {
	dir := t.TempDir()
	for _, value := range []any{
		map[string]bool{"unknown": true},
		RuntimeConfig{Amounts: &Endpoint{URL: "https://example.org", TokenEnv: "KEA_TEST_MISSING_TOKEN"}},
		RuntimeConfig{Amounts: &Endpoint{URL: "http://example.org"}},
		RuntimeConfig{RuleFallback: true},
	} {
		writeConfig(t, dir, value)
		if _, err := buildEngine(dir); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}

func TestOfflineEvaluation(t *testing.T) {
	for _, args := range [][]string{nil, {"-reverse"}} {
		if err := evaluate(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
}
