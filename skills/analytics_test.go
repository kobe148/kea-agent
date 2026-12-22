package skills_test

import (
	"math"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestSandboxedDailyAnalytics(t *testing.T) {
	for _, tc := range []struct {
		a, b int64
		want string
	}{
		{0, math.MaxInt64, "decrease"}, {math.MaxInt64, 0, "increase"}, {0, 0, "unchanged"},
	} {
		rows := skills.SamplePairs()
		rows[0].Current = &tc.a
		rows[0].Previous = &tc.b
		b, err := skills.Analytics(rows)
		if err != nil {
			t.Fatal(err)
		}
		r, err := skills.Catalog(nil, b)
		if err != nil {
			t.Fatal(err)
		}
		task, err := r.Start("a", owner, agent.Input{Skill: "analytics", Ref: "payments", Window: "2026-06-01"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
		if err != nil || got.Next.Reason != tc.want {
			t.Fatal(got, err)
		}
		got.Task.Steps[0].Fact.Values["direction"] = "2"
		if _, err := r.Replay(got.Task); err == nil {
			t.Fatal("accepted forged guest result")
		}
	}
	rows := skills.SamplePairs()
	rows[0].Baseline = "2026-05-30"
	if _, err := skills.Analytics(rows); err == nil {
		t.Fatal("wrong baseline day accepted")
	}
	rows = skills.SamplePairs()
	rows[0].Current = nil
	if _, err := skills.Analytics(rows); err == nil {
		t.Fatal("missing value treated as zero")
	}
}
