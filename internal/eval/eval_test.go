package eval

import (
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
)

func TestRightLabelAloneIsInsufficient(t *testing.T) {
	want := label{Name: "gap", Status: agent.Done, Reason: "page_api_gap", Input: agent.Input{Skill: "reconcile"}, Paths: []string{"api/page/ledger"}, Check: map[string]string{"api.amount": "200"}}
	r := control.Run{Task: agent.Task{ID: "task"}, Next: agent.Decision{Status: agent.Done, Reason: want.Reason, Answer: "重复消费"}}
	result := grade(want, r, control.Trace{TraceID: r.Task.ID, Decision: r.Next})
	if len(result.Failures) != 3 {
		t.Fatal(result)
	}
}
