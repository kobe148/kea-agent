package skills_test

import (
	"context"
	"strings"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestTwoIndependentSpecialists(t *testing.T) {
	b, err := skills.Incident(skills.SampleIncidents())
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for role, member := range b.Skill.Agents {
		member.Provider = agent.ProviderFunc(func(ctx context.Context, p agent.Prompt) (agent.Choice, error) {
			calls = append(calls, role)
			if role != p.Role || len(p.History) > 0 || len(p.Recent) > 0 {
				t.Fatal("cross-agent context", p)
			}
			if role == "investigation" && (!strings.Contains(p.Hint, "Handoff from signals") || !strings.Contains(p.Hint, "errors=true") || strings.Contains(p.Hint, "1200")) {
				t.Fatal(p.Hint)
			}
			return agent.Choice{Tool: p.Allowed[1]}, nil
		})
		b.Skill.Agents[role] = member
	}
	r, err := skills.Catalog(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.Start("id", owner, agent.Input{Skill: "incident", Ref: "checkout", Window: "2026-06-01T12:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	task.Memory = []agent.Turn{{Outcome: "old"}}
	e := agent.Engine{Registry: r}
	var from string
	got, err := e.Run(t.Context(), task, func(_ context.Context, v agent.Event) error {
		if v.From != "" {
			from = v.From
		}
		return nil
	})
	if err != nil || got.Next.Status != agent.Approval || strings.Join(calls, ",") != "signals,investigation" || from != "signals" {
		t.Fatal(got, err, calls)
	}
	if got.Task.Steps[0].Fact.Tool != "latency" || got.Task.Steps[2].Fact.Tool != "changes" {
		t.Fatal(got.Task.Steps)
	}
	got.Task.Steps[2].Role = "signals"
	if _, err = r.Replay(got.Task); err == nil {
		t.Fatal("forged handoff accepted")
	}
}

func TestRoleLimitAndSignalValidation(t *testing.T) {
	rows := skills.SampleIncidents()
	b, _ := skills.Incident(rows)
	m := b.Skill.Agents["signals"]
	m.MaxReads = 1
	b.Skill.Agents["signals"] = m
	r, err := skills.Catalog(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	in := agent.Input{Skill: "incident", Ref: "checkout", Window: rows[0].Window}
	task, _ := r.Start("id", owner, in)
	if _, err = (agent.Engine{Registry: r}).Run(t.Context(), task, nil); err != agent.ErrPolicy {
		t.Fatal(err)
	}
	rows[0].Errors = new(int64(9999))
	b, _ = skills.Incident(rows)
	r, _ = skills.Catalog(nil, b)
	if _, err = (agent.Engine{Registry: r}).Run(t.Context(), task, nil); err != agent.ErrChanged {
		t.Fatal("mixed export", err)
	}
	task, err = r.Start("fresh", owner, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = (agent.Engine{Registry: r}).Run(t.Context(), task, nil); err != agent.ErrEvidence {
		t.Fatal(err)
	}
}
