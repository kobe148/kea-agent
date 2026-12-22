package agent_test

import (
	"bytes"
	"encoding/json/v2"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestPromptCompression(t *testing.T) {
	task := agent.Task{Owner: agent.Owner{Tenant: "private"}, Input: agent.Input{Skill: "reconcile", Ref: "sensitive", Reported: new(int64(123456789)), Question: "hidden"}}
	for range agent.MaxTurns {
		task.Memory = append(task.Memory, agent.Turn{Outcome: "page_api_gap", Tools: []string{"api", "page", "ledger"}})
	}
	task.Memory[0].Outcome = "observed_match"
	d := agent.Decision{Role: "reader", Options: []string{"api", "page"}}
	p, err := agent.BuildPrompt(task, d, 300)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > 300 || len(p.Recent) == 0 || p.Recent[0].Outcome != "observed_match" ||
		p.Earlier["page_api_gap"]+len(p.Recent) != agent.MaxTurns {
		t.Fatal(string(raw), err)
	}
	for _, secret := range []string{"private", "sensitive", "123456789", "hidden"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("private data reached the planner")
		}
	}
	p.Recent[0].Tools[0] = "malicious"
	if task.Memory[0].Tools[0] != "api" {
		t.Fatal("planner mutated the checkpoint")
	}
	if _, err = agent.BuildPrompt(task, d, 20); err != agent.ErrLimit {
		t.Fatal("truncated mandatory fields")
	}
}
