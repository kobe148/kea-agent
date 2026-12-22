package skills_test

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

var owner = agent.Owner{Tenant: "demo", Actor: "tester"}

func TestReconcile(t *testing.T) {
	r, err := skills.Registry(skills.Reconcile(skills.SampleAmounts))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ref      string
		reported *int64
		reason   string
		status   agent.Status
		reads    int
	}{
		{"order-42", nil, "need_window_and_amount", agent.Waiting, 0},
		{"order-42", new(int64(400)), "page_api_gap", agent.Done, 3},
		{"order-42", new(int64(200)), "report_conflict", agent.Review, 2},
		{"order-43", new(int64(400)), "api_ledger_gap", agent.Done, 3},
		{"order-44", new(int64(400)), "three_way_conflict", agent.Review, 3},
		{"order-45", new(int64(0)), "observed_match", agent.Done, 2},
		{"order-46", new(int64(math.MaxInt64)), "observed_match", agent.Done, 2},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			task, err := r.Start("demo", owner, agent.Input{Skill: "reconcile", Ref: tc.ref, Window: "2026-06-01", Reported: tc.reported})
			if err != nil {
				t.Fatal(err)
			}
			got, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
			if err != nil || got.Next.Reason != tc.reason || got.Next.Status != tc.status || len(got.Task.Steps) != tc.reads {
				t.Fatal(got, err)
			}
		})
	}
}

func TestPageFirstStopsOnConflict(t *testing.T) {
	r, err := skills.Registry(skills.Reconcile(skills.SampleAmounts))
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.Start("demo", owner, agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(399))})
	if err != nil {
		t.Fatal(err)
	}
	e := agent.Engine{Registry: r, Provider: agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) { return agent.Choice{Tool: "page"}, nil })}
	result, err := e.Run(t.Context(), task, nil)
	if err != nil || result.Next.Reason != "report_conflict" || len(result.Task.Steps) != 1 {
		t.Fatal(result, err)
	}
}

func TestWrongUnitAndMissingData(t *testing.T) {
	read := func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		f, err := skills.SampleAmounts(ctx, q)
		if err == nil {
			f.Values["unit"] = "usd"
		}
		return f, err
	}
	r, err := skills.Registry(skills.Reconcile(read))
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]error{"order-42": agent.ErrEvidence, "missing": agent.ErrUnavailable} {
		task, err := r.Start("demo", owner, agent.Input{Skill: "reconcile", Ref: ref, Window: "2026-06-01", Reported: new(int64(400))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = (agent.Engine{Registry: r}).Run(t.Context(), task, nil); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
}
