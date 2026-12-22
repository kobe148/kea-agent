package skills_test

import (
	"errors"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestCapabilityManifest(t *testing.T) {
	b := skills.Reconcile(skills.SampleAmounts)
	for _, raw := range []string{
		`{"name":"reconcile","edition":"2","description":"v2","roles":{"a":["api","ledger","page"]}}`,
		`{"name":"reconcile","edition":"1","description":"v1","roles":{"a":["api","ledger","page","new"]}}`,
		`{"name":"reconcile","edition":"1","description":"v1","roles":{"a":["api"]}}`,
		`{"name":"reconcile","edition":"1","description":"v1","roles":{"a":["api","ledger","page"]},"exec":"no"}`,
	} {
		if _, err := skills.Bind(b, []byte(raw)); !errors.Is(err, agent.ErrPolicy) {
			t.Fatal("invalid manifest accepted", raw)
		}
	}
	bad, err := skills.Bind(b, []byte(`{"name":"reconcile","edition":"1","description":"v1","roles":{"investigator":["ledger"],"auditor":["api","page"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	r, err := skills.Registry(bad)
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.Start("id", owner, agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Replay(task); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal("role escaped")
	}
	live, err := skills.Catalog(map[string]string{"reconcile": "live"}, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = live.Replay(task); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("changed source accepted")
	}
}
