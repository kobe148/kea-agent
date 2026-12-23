package skills_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/perp"
	"github.com/kobe148/kea-agent/skills"
)

func perpEngine(t *testing.T, cases []perp.Case) agent.Engine {
	t.Helper()
	bundles, err := skills.Perpetuals(cases)
	if err != nil {
		t.Fatal(err)
	}
	r, err := skills.Catalog(nil, bundles...)
	if err != nil {
		t.Fatal(err)
	}
	return agent.Engine{Registry: r, Provider: agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		t.Fatal("deterministic accounting invoked a model")
		return agent.Choice{}, agent.ErrProvider
	})}
}

func TestPinnedPerpRevision(t *testing.T) {
	cases, err := perp.Examples()
	if err != nil {
		t.Fatal(err)
	}
	e := perpEngine(t, cases)
	in := agent.Input{Skill: "perp_reconcile", Ref: "case-42", Window: cases[0].Window}
	task, err := e.Registry.Start("run", owner, in)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.Advance(t.Context(), task, nil)
	if err != nil {
		t.Fatal(err)
	}
	last, err := e.Run(t.Context(), first.Task, nil)
	if err != nil || last.Next.Reason != "missing_entry" || len(last.Task.Steps) != 3 {
		t.Fatal(last.Next, err)
	}

	// Replacing a case with another revision of the same resource blocks
	// new reads, while old observations remain reproducible without I/O.
	cases[0].Digest = strings.Repeat("a", 64)
	revised := perpEngine(t, cases)
	if _, err = revised.Advance(t.Context(), first.Task, nil); !errors.Is(err, agent.ErrChanged) {
		t.Fatal("mixed cuts", err)
	}
	d, err := revised.Registry.Replay(last.Task)
	if err != nil || d.Reason != "missing_entry" {
		t.Fatal(d, err)
	}
	last.Task.Steps[2].Fact.Values["status"] = "done"
	if _, err = revised.Registry.Replay(last.Task); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("modified outcome", err)
	}
}

func TestPerpNoCrossScopeOrModelReads(t *testing.T) {
	cases, err := perp.Examples()
	if err != nil {
		t.Fatal(err)
	}
	e := perpEngine(t, cases)
	if _, err := skills.Perpetuals(append(cases, cases[0])); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal("ambiguous binding")
	}
	for _, name := range e.Registry.Skills() {
		for _, key := range []struct{ tenant, ref, window string }{
			{"other", "settled", cases[0].Window},
			{"demo", "not-bound", cases[0].Window},
			{"demo", "settled", "2026-06-01T12:00:01Z"},
			{"demo", "settled", cases[0].Window},
		} {
			in := agent.Input{Skill: name, Ref: key.ref, Window: key.window}
			task, err := e.Registry.Start("run", agent.Owner{Tenant: key.tenant, Actor: "user"}, in)
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.Run(t.Context(), task, nil)
			if key.tenant == "demo" && key.ref == "settled" && key.window == cases[0].Window {
				if err != nil || got.Next.Status != agent.Done {
					t.Fatal(name, got.Next, err)
				}
			} else if !errors.Is(err, agent.ErrUnavailable) || len(got.Task.Steps) != 0 {
				t.Fatal("read outside scope", name, got.Next, err)
			}
		}
	}
}
