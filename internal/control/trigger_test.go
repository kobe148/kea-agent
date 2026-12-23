package control

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

func ruleFor(l *lab) Trigger {
	return Trigger{Name: "report", Owner: l.p.owner, Kind: "event", Workflow: orchestration.Spec{
		Tasks: []orchestration.Task{{Name: "compare", Input: full()}},
	}}
}
func (l *lab) triggered(t *testing.T, rule Trigger) *Service {
	t.Helper()
	s, err := OpenWithLimits(t.Context(), l.path, l.a, l.s.engine, l.s.limits, rule)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTriggerAdmissionAcrossProcesses(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	rule := ruleFor(l)
	event := Delivery{EventID: "delivery-secret-1234"}
	if _, _, err := l.s.Deliver(ctx, l.p, "report", event); !errors.Is(err, ErrNotFound) {
		t.Fatal("enabled by default")
	}
	l.s.limits.TenantPending = 1
	s := l.triggered(t, rule)
	peer := l.triggered(t, rule)
	// Changing the caller's slice cannot change a live service's policy.
	*rule.Workflow.Tasks[0].Input.Reported = 200
	updated := l.triggered(t, rule)
	var wg sync.WaitGroup
	ids := make(chan string, 4)
	var created int
	var mu sync.Mutex
	for _, server := range []*Service{s, peer, s, peer} {
		wg.Go(func() {
			w, fresh, err := server.Deliver(ctx, l.p, "report", event)
			if err != nil {
				t.Error(err)
				return
			}
			if fresh {
				mu.Lock()
				created++
				mu.Unlock()
			}
			ids <- w.ID
		})
	}
	wg.Wait()
	close(ids)
	id := <-ids
	if created != 1 || id == "" {
		t.Fatal(created, id)
	}
	for other := range ids {
		if other != id {
			t.Fatal("duplicate workflow")
		}
	}
	w := l.view(t, id)
	if w.Origin == nil || w.Origin.Kind != "event" || w.Origin.Name != "report" || *l.get(t, w.Tasks[0].RunID).Task.Input.Reported != 400 {
		t.Fatal(w)
	}
	var idem string
	if err := s.db.QueryRow("SELECT idem FROM workflows WHERE id=?", id).Scan(&idem); err != nil || strings.Contains(idem, event.EventID) {
		t.Fatal("raw event ID stored")
	}
	if _, _, err := s.SubmitWorkflow(ctx, l.p, idem, rule.Workflow); !errors.Is(err, agent.ErrInput) {
		t.Fatal("internal key collision", err)
	}
	if _, _, err := updated.Deliver(ctx, l.p, "report", event); !errors.Is(err, ErrConflict) {
		t.Fatal("changed specification", err)
	}
	if _, _, err := peer.Deliver(ctx, l.p, "report", Delivery{EventID: "another"}); !errors.Is(err, agent.ErrLimit) {
		t.Fatal("quota escaped", err)
	}
	if l.drain(t) != 3 || l.view(t, id).Tasks[0].Reason != "page_api_gap" {
		t.Fatal("wrong execution")
	}
	if _, _, err := s.Deliver(ctx, l.other(t, "elsewhere"), "report", event); !errors.Is(err, ErrNotFound) {
		t.Fatal("tenant leak", err)
	}
	acc := l.account
	acc.Read = nil
	if err := l.a.Replace([]Account{acc}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := peer.Deliver(ctx, l.p, "report", event); !errors.Is(err, agent.ErrDenied) {
		t.Fatal("revoked retry", err)
	}
}

func TestTriggerIntervalBoundaries(t *testing.T) {
	l := newLab(t, nil)
	rule := ruleFor(l)
	rule.Kind, rule.EveryMinutes = "interval", 5
	s := l.triggered(t, rule)
	now := time.Date(2026, time.June, 1, 12, 4, 59, 0, time.UTC)
	s.now = func() time.Time { return now }
	tick := func(stamp string) (Workflow, bool, error) {
		return s.Deliver(t.Context(), l.p, rule.Name, Delivery{ScheduledFor: stamp})
	}
	for _, stamp := range []string{"", "2026-06-01", "2026-06-01T12:04:11+00:00", "2026-06-01T12:04:11.1Z"} {
		if _, _, err := tick(stamp); !errors.Is(err, agent.ErrInput) {
			t.Fatal(stamp, err)
		}
	}
	for _, stamp := range []string{"2026-06-01T11:59:59Z", "2026-06-01T12:05:00Z"} {
		if _, _, err := tick(stamp); !errors.Is(err, ErrConflict) {
			t.Fatal(stamp, err)
		}
	}
	first, fresh, err := tick("2026-06-01T12:00:01Z")
	if err != nil || !fresh || first.Origin.Slot != "2026-06-01T12:00:00Z" {
		t.Fatal(first, err)
	}
	if w, fresh, err := tick("2026-06-01T12:04:59Z"); err != nil || fresh || w.ID != first.ID {
		t.Fatal("same slot", err)
	}
	now = now.Add(time.Second)
	if w, fresh, err := tick("2026-06-01T12:00:01Z"); err != nil || fresh || w.ID != first.ID {
		t.Fatal("late retry", err)
	}
	if w, fresh, err := tick("2026-06-01T12:05:00Z"); err != nil || !fresh || w.ID == first.ID {
		t.Fatal("next slot", err)
	}
}

func TestTriggersRejectUntrustedInputs(t *testing.T) {
	l := newLab(t, nil)
	reg := l.s.engine.Registry
	valid := ruleFor(l)
	if _, err := compileTriggers(reg, []Trigger{valid, valid}); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal("duplicate trigger")
	}
	for _, change := range []func(*Trigger){
		func(r *Trigger) { r.Kind = "other" }, func(r *Trigger) { r.EveryMinutes = 1 }, func(r *Trigger) { r.Kind = "interval" },
		func(r *Trigger) { r.Name = "../job" }, func(r *Trigger) { r.Owner.Actor = "" }, func(r *Trigger) { r.Workflow.Tasks = nil },
		func(r *Trigger) { r.Workflow.Tasks[0].Input.Reported = nil },
		func(r *Trigger) { r.Workflow.Tasks[0].Input.Skill = "browser" },
		func(r *Trigger) { r.Workflow.Tasks[0].Input.Skill = "agent_review" },
	} {
		rule := ruleFor(l)
		change(&rule)
		if _, err := compileTriggers(reg, []Trigger{rule}); !errors.Is(err, agent.ErrPolicy) {
			t.Fatal(rule.Name, err)
		}
	}
	s := l.triggered(t, valid)
	for _, d := range []Delivery{{}, {EventID: "event/2"}, {EventID: "second", ScheduledFor: "2026-06-01T12:00:00Z"}} {
		if _, _, err := s.Deliver(t.Context(), l.p, "report", d); !errors.Is(err, agent.ErrInput) {
			t.Fatal(err)
		}
	}
}
