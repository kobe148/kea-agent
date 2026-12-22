package skills_test

import (
	"strings"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestReportRequiresCompleteTests(t *testing.T) {
	for _, tc := range []struct {
		actions string
		reason  string
	}{
		{"start,run,xpass,pass", "tests_passed"},
		{"start,run,xpass", "report_incomplete"},
		{"start,run,pass", "report_incomplete"},
		{"start,pass", "tests_skipped"},
		{"start,run,xskip,pass", "tests_skipped"},
		{"start,run,xfail,pass", "tests_failed"},
		{"start,run,xfail,fail", "tests_failed"},
		{"start,xpass,pass", "invalid_evidence"},
		{"start,pass,pass", "invalid_evidence"},
	} {
		var raw string
		for a := range strings.SplitSeq(tc.actions, ",") {
			test := ""
			if strings.HasPrefix(a, "x") || a == "run" {
				test = `,"Test":"TestX"`
			}
			raw += `{"Action":"` + strings.TrimPrefix(a, "x") + `","Package":"x"` + test + "}\n"
		}
		b, err := skills.Delivery([]skills.Artifact{{Tenant: "demo", Ref: "ci", Name: "ci.ndjson", Packages: []string{"x"}, Data: []byte(raw)}})
		if err != nil {
			t.Fatal(err)
		}
		r, err := skills.Catalog(nil, b)
		if err != nil {
			t.Fatal(err)
		}
		task, _ := r.Start("id", owner, agent.Input{Skill: "delivery", Ref: "ci"})
		got, err := (agent.Engine{Registry: r}).Run(t.Context(), task, nil)
		reason := got.Next.Reason
		if err != nil {
			reason = agent.Code(err)
		}
		if reason != tc.reason {
			t.Fatal(tc, reason)
		}
	}
}
