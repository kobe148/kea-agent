package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

// The optional real inference path accepts only an explicit loopback port.
// No account credentials, operator directory or ambient proxies are used.
var localPlanner = flag.String("kea-local-planner", "", "optional local planner IP:port for the skill budget test")

// Capture the real serialized body at the HTTP transport boundary. The
// capture belongs to this synthetic test and is never logged or persisted.
type sampleTransport struct {
	base   http.RoundTripper
	bodies [][]byte
}

func (s *sampleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy, err := r.GetBody()
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(copy)
	copy.Close()
	if err != nil {
		return nil, err
	}
	s.bodies = append(s.bodies, raw)
	return s.base.RoundTrip(r)
}

// The extra skills have distinct names, nontrivial descriptions, roles
// and real tool bindings. Accidentally sending even an index will change
// the on-wire request, including its schema, and fail this regression.
func sizedCatalog(t *testing.T, count int) *agent.Registry {
	t.Helper()
	selected := skills.Reconcile(skills.SampleAmounts)
	raw, err := json.Marshal(skills.Manifest{Name: "reconcile", Edition: "1", Description: "The selected policy description stays local.",
		Roles: map[string][]string{"investigator": {"api", "page"}, "auditor": {"ledger"}}})
	if err != nil {
		t.Fatal(err)
	}
	selected, err = skills.Bind(selected, raw)
	if err != nil {
		t.Fatal(err)
	}
	bundles := []skills.Bundle{selected}
	for i := 1; i < count; i++ {
		name := fmt.Sprintf("unselected_%04d", i)
		tool := name + "_tool"
		desc := strings.Repeat("Unrelated capability. ", 12) + name
		declaration := skills.Manifest{Name: name, Edition: "1", Description: desc, Roles: map[string][]string{"reader": {tool}}}
		raw, err := json.Marshal(declaration)
		if err != nil {
			t.Fatal(err)
		}
		b, err := skills.Bind(skills.Bundle{Skill: agent.Skill{
			Name: name, Edition: "1", Tools: []string{tool}, Validate: selected.Skill.Validate,
			Decide: func(agent.Input, []agent.Step) agent.Decision {
				return agent.Decision{Status: agent.Ready, Role: "reader", Options: []string{tool}}
			}},
			Tools: []agent.Tool{{Name: tool, Description: desc, Read: func(context.Context, agent.Query) (agent.Fact, error) {
				t.Fatal("inactive tool executed")
				return agent.Fact{}, agent.ErrDenied
			}, Validate: func(agent.Query, agent.Fact) error { return agent.ErrEvidence }}},
		}, raw)
		if err != nil {
			t.Fatal(err)
		}
		bundles = append(bundles, b)
	}
	reg, err := skills.Registry(bundles...)
	if err != nil || len(reg.Skills()) != count {
		t.Fatal("catalog", err)
	}
	return reg
}

func TestSkillCatalogIsolation(t *testing.T) {
	var endpoint string
	if *localPlanner == "" {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, goodBody)
		}))
		defer srv.Close()
		endpoint = srv.URL
	} else {
		addr, err := netip.ParseAddrPort(*localPlanner)
		if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
			t.Fatal("loopback address required")
		}
		endpoint = "http://" + addr.String() + "/v1/chat/completions"
	}
	chat, err := NewChat(endpoint, "kea-local", "", 8*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wire := &sampleTransport{base: chat.client.Transport}
	chat.client.Transport = wire
	var first []byte
	var tokens int64
	for _, count := range []int{1, 10, 100, 1000} {
		reg := sizedCatalog(t, count)
		planner, err := NewRouter(Route{Provider: chat, Parallel: 1, PerSecond: 10})
		if err != nil {
			t.Fatal(err)
		}
		e := agent.Engine{Registry: reg, Provider: planner, Timeout: 10 * time.Second}
		task, err := reg.Start("synthetic", agent.Owner{Tenant: "demo", Actor: "tester"}, agent.Input{
			Skill: "reconcile", Ref: "order-42", Reported: new(int64(400)), Window: "2026-06-01", Question: "private-free-text",
		})
		if err != nil {
			t.Fatal(err)
		}
		wire.bodies = nil
		var plan agent.Event
		tr, err := e.Run(t.Context(), task, func(_ context.Context, ev agent.Event) error {
			if ev.Kind == "plan.completed" {
				if ev.By == "model" {
					plan = ev
				} else if ev.By != "forced" || ev.PromptBytes != 0 || ev.RequestBytes != 0 {
					t.Fatal("forced step planned")
				}
			}
			return nil
		})
		if err != nil || tr.Next.Reason != "page_api_gap" || len(wire.bodies) != 1 || len(tr.Task.Steps) != 3 {
			t.Fatal("unexpected run", err, tr.Next)
		}
		raw := wire.bodies[0]
		for _, needle := range []string{"unselected_", "Unrelated capability", "selected policy description", "private-free-text", "order-42", "ledger", "tester"} {
			if bytes.Contains(raw, []byte(needle)) {
				t.Fatal("unnecessary data in request")
			}
		}
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal(raw, &body) != nil || len(body.Messages) != 2 || len(body.Messages[1].Content) != plan.PromptBytes ||
			plan.PromptBytes > 512 || int64(len(raw)) != plan.RequestBytes || len(plan.Calls) != 1 || plan.Calls[0].RequestBytes != plan.RequestBytes {
			t.Fatal("mismatched prompt/request meter")
		}
		if first == nil {
			first = raw
			tokens = plan.InputTokens
		}
		if !bytes.Equal(first, raw) || tokens != plan.InputTokens || tokens <= 0 {
			t.Fatal("catalog size changed the request or token count")
		}
		t.Logf("skills=%d prompt_bytes=%d request_bytes=%d sha256=%x model_calls=1", count, plan.PromptBytes, plan.RequestBytes, sha256.Sum256(raw))
		if *localPlanner != "" {
			t.Logf("measured skills=%d input_tokens=%d output_tokens=%d", count, plan.InputTokens, plan.OutputTokens)
		}
	}
}
