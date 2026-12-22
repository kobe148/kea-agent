package skills_test

import (
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestGoReviewPhysicalLocations(t *testing.T) {
	code := skills.SampleCode()
	code[0].Data = []byte("package x\nfunc work(){for{\n//line fake.go:900\ndefer cleanup()\n}}\n")
	b, err := skills.CodeReview(code)
	if err != nil {
		t.Fatal(err)
	}
	code[0].Data[0] = '?' // changes after registration cannot affect this run
	r, err := skills.Catalog(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	task, _ := r.Start("x", owner, agent.Input{Skill: "code_review", Ref: "batch"})
	got, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
	if err != nil || got.Next.Reason != "defer_in_loop" || got.Task.Steps[0].Fact.Values["first_line"] != "4" {
		t.Fatal(got, err)
	}
	task, _ = r.Start("x", owner, agent.Input{Skill: "code_review", Ref: "scoped"})
	got, err = (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
	if err != nil || got.Next.Reason != "rule_clear" {
		t.Fatal(got, err)
	}
}

func TestGoReviewRejectsBrokenFiles(t *testing.T) {
	bad := skills.SampleCode()
	bad[0].Name = "../other.go"
	if _, err := skills.CodeReview(bad); err == nil {
		t.Fatal("accepted a path")
	}
	bad = skills.SampleCode()
	bad[0].Data = []byte("package wrong {")
	b, _ := skills.CodeReview(bad)
	r, _ := skills.Catalog(nil, b)
	task, _ := r.Start("x", owner, agent.Input{Skill: "code_review", Ref: "batch"})
	if _, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil); err != agent.ErrEvidence {
		t.Fatal(err)
	}
}
