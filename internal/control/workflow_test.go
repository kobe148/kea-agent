package control

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

func joined() orchestration.Spec {
	other := full()
	other.Ref = "order-43"
	return orchestration.Spec{Tasks: []orchestration.Task{
		{Name: "left", Input: full()}, {Name: "right", Input: other},
		{Name: "join", Input: full(), Needs: []string{"left", "right"}},
		{Name: "tail", Input: full(), Needs: []string{"join"}},
	}}
}

func (l *lab) graph(t *testing.T, spec orchestration.Spec) Workflow {
	t.Helper()
	w, created, err := l.s.SubmitWorkflow(t.Context(), l.p, "batch", spec)
	if err != nil || !created {
		t.Fatalf("created=%t: %v", created, err)
	}
	return w
}

func (l *lab) view(t *testing.T, id string) Workflow {
	t.Helper()
	w, err := l.s.GetWorkflow(t.Context(), l.p, id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkflowAdmissionAtomicAndIdempotent(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	invalid := joined()
	invalid.Tasks[3].Input.Window = "invalid"
	if _, _, err := l.s.SubmitWorkflow(ctx, l.p, "batch", invalid); !errors.Is(err, agent.ErrInput) {
		t.Fatal(err)
	}
	l.s.limits.TenantPending = 3
	if _, _, err := l.s.SubmitWorkflow(ctx, l.p, "batch", joined()); !errors.Is(err, agent.ErrLimit) {
		t.Fatal(err)
	}
	l.s.limits.TenantPending = 4
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	created := make(chan bool, 8)
	for range cap(ids) {
		wg.Go(func() {
			w, fresh, err := l.s.SubmitWorkflow(ctx, l.p, "batch", joined())
			if err != nil {
				t.Error(err)
				return
			}
			ids <- w.ID
			if fresh {
				created <- true
			}
		})
	}
	wg.Wait()
	close(ids)
	id := <-ids
	if id == "" || len(created) != 1 {
		t.Fatal(id, len(created))
	}
	for got := range ids {
		if got != id {
			t.Fatal(got)
		}
	}
	if _, _, err := l.s.Submit(ctx, l.p, "batch", full()); !errors.Is(err, agent.ErrLimit) {
		t.Fatal("held task bypassed limit", err)
	}
	changed := joined()
	changed.Tasks[3].Needs = nil
	if _, _, err := l.s.SubmitWorkflow(ctx, l.p, "batch", changed); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if got := l.drain(t); got != 12 {
		t.Fatal(got)
	}
	w := l.view(t, id)
	if w.Status != "done" || w.Units != 12 || w.Tasks[2].Version != 5 || len(w.Tasks[2].Inbox) != 2 ||
		w.Tasks[2].Inbox[1].Checksum != w.Tasks[1].Checksum || w.Tasks[3].Inbox[0].From != "join" {
		t.Fatalf("%+v", w)
	}
	if _, fresh, err := l.s.Submit(ctx, l.p, "batch", full()); err != nil || !fresh {
		t.Fatal(err)
	}
}

func TestWorkflowParallelLeasesPauseDrainAndCancel(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	w := l.graph(t, joined())
	other, err := Open(ctx, l.path, l.a, l.s.engine)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	a, ok, err := l.s.claim(ctx)
	if err != nil || !ok || a.Node != "left" {
		t.Fatal(ok, err)
	}
	b, ok, err := other.claim(ctx)
	if err != nil || !ok || b.Node != "right" {
		t.Fatal(ok, err)
	}
	if _, ok, err := other.claim(ctx); err != nil || ok {
		t.Fatal("early join", err)
	}
	w, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "pause", w.Revision)
	if err != nil || w.Status != "paused" || w.InFlight != 2 {
		t.Fatal(w, err)
	}
	tr, err := l.s.engine.Advance(ctx, a.Task, func(ctx context.Context, e agent.Event) error { return l.s.progress(ctx, a, &e) })
	if err != nil {
		t.Fatal(err)
	}
	if err = l.s.finish(ctx, a, tr, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := other.claim(ctx); err != nil || ok {
		t.Fatal("paused", err)
	}
	if _, err = other.CommandWorkflow(ctx, l.p, w.ID, "cancel", 1); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	w, err = other.CommandWorkflow(ctx, l.p, w.ID, "cancel", w.Revision)
	if err != nil || w.Status != "cancelled" || w.InFlight != 0 {
		t.Fatal(w, err)
	}
	if err = other.finish(ctx, b, agent.Transition{}, agent.ErrUnavailable); !errors.Is(err, ErrLease) {
		t.Fatal("late result", err)
	}
	for _, n := range w.Tasks {
		if n.Status != agent.Cancelled {
			t.Fatal(n)
		}
	}
	if _, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "resume", w.Revision); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestWorkflowReopenAndBranchFailure(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	spec := joined()
	spec.Tasks[0].Input.Reported = new(int64(0))
	w := l.graph(t, spec)
	w, err := l.s.CommandWorkflow(ctx, l.p, w.ID, "pause", w.Revision)
	if err != nil {
		t.Fatal(err)
	}
	engine := l.s.engine
	if err = l.s.Close(); err != nil {
		t.Fatal(err)
	}
	l.s, err = Open(ctx, l.path, l.a, engine)
	if err != nil {
		t.Fatal(err)
	}
	if l.drain(t) != 0 {
		t.Fatal("pause lost")
	}
	if _, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "resume", w.Revision); err != nil {
		t.Fatal(err)
	}
	if n := l.drain(t); n != 5 {
		t.Fatal(n)
	}
	w = l.view(t, w.ID)
	if w.Status != "review" || w.Tasks[0].Reason != "report_conflict" || w.Tasks[1].Status != agent.Done {
		t.Fatal(w)
	}
	for _, n := range w.Tasks[2:] {
		if n.Attempts != 0 || n.Units != 0 || n.Reason != "dependency_failed" {
			t.Fatal(n)
		}
	}
}

func TestWorkflowScopeRotationAndRevocation(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	w := l.graph(t, joined())
	other := l.account
	other.Owner.Actor = "other"
	token := rand.Text()
	other.TokenHash = TokenHash(token)
	if err := l.a.Replace([]Account{l.account, other}); err != nil {
		t.Fatal(err)
	}
	p, err := l.a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.GetWorkflow(ctx, p, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	r, ok, err := l.s.claim(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	reduced := l.account
	reduced.Read = reduced.Read[:1]
	if err = l.a.Replace([]Account{reduced}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.GetWorkflow(ctx, l.p, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = l.s.Get(ctx, l.p, r.Task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = l.s.progress(ctx, r, nil); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if err = l.s.finish(ctx, r, agent.Transition{}, nil); err != nil {
		t.Fatal(err)
	}
	l.drain(t)
	if err = l.a.Replace([]Account{l.account}); err != nil {
		t.Fatal(err)
	}
	w = l.view(t, w.ID)
	if w.Status != "review" || w.Tasks[0].Reason != "access_denied" || w.Tasks[1].Attempts != 0 {
		t.Fatal(w)
	}
}

func TestWorkflowDecisionAndDeadline(t *testing.T) {
	ctx := t.Context()
	for _, decision := range []string{"approve", "reject"} {
		l := pending(t)
		in := agent.Input{Skill: "incident", Ref: "checkout", Window: "2026-06-01T12:00:00Z"}
		w := l.graph(t, orchestration.Spec{Tasks: []orchestration.Task{
			{Name: "gate", Input: in}, {Name: "next", Input: in, Needs: []string{"gate"}},
		}})
		if l.drain(t) != 4 {
			t.Fatal("ran dependent early")
		}
		w = l.view(t, w.ID)
		if w.Status != "waiting" || w.Tasks[0].Status != agent.Approval || w.Tasks[1].Status != orchestration.Blocked {
			t.Fatal(w)
		}
		offer, err := l.s.Proposal(ctx, l.reviewer, w.Tasks[0].RunID)
		if err != nil {
			t.Fatal(err)
		}
		vote := Vote{Version: offer.Version, Digest: offer.Digest, Decision: decision}
		w, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "pause", w.Revision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.s.Resolve(ctx, l.reviewer, offer.ID, vote); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		if _, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "resume", w.Revision); err != nil {
			t.Fatal(err)
		}
		if _, err = l.s.Resolve(ctx, l.reviewer, offer.ID, vote); err != nil {
			t.Fatal(err)
		}
		n := l.drain(t)
		if decision == "approve" && n != 4 || decision == "reject" && n != 0 {
			t.Fatal(decision, n)
		}
	}
	l := newLab(t, nil)
	w := l.graph(t, joined())
	if _, err := l.s.CommandWorkflow(ctx, l.p, w.ID, "pause", 1); err != nil {
		t.Fatal(err)
	}
	l.s.now = func() time.Time { return time.UnixMilli(w.Deadline).Add(time.Minute) }
	l.drain(t)
	w = l.view(t, w.ID)
	if w.Status != "review" || w.Units != 0 {
		t.Fatal(w)
	}
}

func TestWorkflowMissingBlockedTraceDoesNotStarveQueue(t *testing.T) {
	l := newLab(t, nil)
	w := l.graph(t, joined())
	if _, err := l.s.db.Exec("DELETE FROM trace_heads WHERE run_id=?", w.Tasks[2].RunID); err != nil {
		t.Fatal(err)
	}
	standalone := l.submit(t, "standalone", full())
	if n := l.drain(t); n != 4 || l.get(t, standalone.Task.ID).Next.Status != agent.Done {
		t.Fatal(n)
	}
}

func TestWorkflowQuarantinesBadManifest(t *testing.T) {
	l := newLab(t, nil)
	w := l.graph(t, joined())
	if _, err := l.s.db.Exec("UPDATE workflows SET checksum='wrong'"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.GetWorkflow(t.Context(), l.p, w.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
	standalone := l.submit(t, "standalone", full())
	if n := l.drain(t); n != 4 || l.get(t, standalone.Task.ID).Next.Status != agent.Done {
		t.Fatal(n)
	}
}
