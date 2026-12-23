package control

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/internal/orchestration"
	"github.com/kobe148/kea-agent/skills"
)

func testTab(t *testing.T) (*lab, Run, PairRequest) {
	t.Helper()
	reg, err := skills.Catalog(nil, browser.Bundle())
	if err != nil {
		t.Fatal(err)
	}
	l := withRegistry(t, reg, []Resource{{"browser", "portal.example"}})
	r := l.submit(t, "diagnose", agent.Input{Skill: "browser", Ref: "portal.example"})
	if r.Next.Reason != "browser_required" || l.drain(t) != 0 {
		t.Fatal(r)
	}
	return l, r, PairRequest{Version: r.Version, Plan: browser.Plan{{Op: "inspect"}, {Op: "click", Target: "button", Label: "Details"}}}
}
func pageObservation() browser.Observation {
	return browser.Observation{Op: "inspect", Code: "ok", Metrics: map[string]int64{
		"width": 1440, "height": 910, "overflow_px": 0, "ttfb_ms": 142, "dom_ms": 702, "load_ms": 801, "paint_ms": 380,
		"resources": 118, "requests": 12, "opaque": 4, "http_4xx": 0, "http_5xx": 0, "slowest_ms": 350, "broken_images": 0, "rows": 27, "canvases": 2,
	}}
}
func TestBrowserSingleUseAndEvidence(t *testing.T) {
	l, r, plan := testTab(t)
	ctx := t.Context()
	offer, err := l.s.PairTab(ctx, l.p, r.Task.ID, plan)
	if err != nil {
		t.Fatal(err)
	}
	site := TabRequest{Site: r.Task.Input.Ref}
	if _, err = l.s.Tab(ctx, offer.Secret, "connect", TabRequest{Site: "unrelated.example"}); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	bound, err := l.s.Tab(ctx, offer.Secret, "connect", site)
	if err != nil || bound.Secret == offer.Secret || bound.Secret == "" || bound.Next.Op != "inspect" {
		t.Fatal(err)
	}
	if _, err = l.s.Tab(ctx, offer.Secret, "connect", site); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = l.s.PairTab(ctx, l.p, r.Task.ID, plan); !errors.Is(err, ErrConflict) {
		t.Fatal("live session replaced", err)
	}
	ack := TabRequest{Observation: new(pageObservation())}
	if _, err = l.s.Tab(ctx, bound.Secret, "ack", ack); !errors.Is(err, ErrConflict) {
		t.Fatal("unclaimed action", err)
	}
	if _, err = l.s.Tab(ctx, bound.Secret, "take", TabRequest{}); err != nil {
		t.Fatal(err)
	}
	ack.Observation.Metrics["raw_body"] = 1
	if _, err = l.s.Tab(ctx, bound.Secret, "ack", ack); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("raw field", err)
	}
	delete(ack.Observation.Metrics, "raw_body")
	next, err := l.s.Tab(ctx, bound.Secret, "ack", ack)
	if err != nil || next.Index != 1 || next.Next.Op != "click" {
		t.Fatal(next, err)
	}
	if _, err = l.s.Tab(ctx, bound.Secret, "take", TabRequest{Index: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Tab(ctx, bound.Secret, "take", TabRequest{Index: 1}); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate click", err)
	}
	last := TabRequest{Index: 1, Observation: &browser.Observation{Op: "click", Code: "ok", Metrics: map[string]int64{"matches": 1, "visible": 1}}}
	end, err := l.s.Tab(ctx, bound.Secret, "ack", last)
	if err != nil || !end.Done {
		t.Fatal(end, err)
	}
	if _, err = l.s.Tab(ctx, bound.Secret, "ack", last); !errors.Is(err, agent.ErrDenied) {
		t.Fatal("duplicate receipt", err)
	}
	if l.drain(t) != 1 {
		t.Fatal("browser verification")
	}
	got := l.get(t, r.Task.ID)
	if got.Next.Reason != "browser_observed" || got.Units != 1 || len(got.Task.Steps) != 1 {
		t.Fatal(got)
	}
	encoded, _ := encode(got)
	for _, secret := range []string{offer.Secret, bound.Secret, "Details"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("session metadata leaked")
		}
	}
	if _, err := l.s.Replay(ctx, l.p, r.Task.ID); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserStopsOnExpiryRevocationAndCancellation(t *testing.T) {
	ctx := t.Context()
	for _, reason := range []string{"expired", "stop", "revoke", "owner_cancel"} {
		t.Run(reason, func(t *testing.T) {
			l, r, plan := testTab(t)
			ticket, err := l.s.PairTab(ctx, l.p, r.Task.ID, plan)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := l.s.Tab(ctx, ticket.Secret, "connect", TabRequest{Site: "portal.example"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.s.Tab(ctx, bound.Secret, "take", TabRequest{}); err != nil {
				t.Fatal(err)
			}
			switch reason {
			case "expired":
				l.s.now = func() time.Time { return time.UnixMilli(bound.Deadline) }
				if l.drain(t) != 1 || l.get(t, r.Task.ID).Next.Reason != "browser_disconnected" {
					t.Fatal("lost session was retried")
				}
			case "stop":
				_, err = l.s.Tab(ctx, bound.Secret, "stop", TabRequest{})
			case "revoke":
				err = l.a.Replace(nil)
			case "owner_cancel":
				_, err = l.s.Cancel(ctx, l.p, r.Task.ID, r.Version)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.s.Tab(ctx, bound.Secret, "ack", TabRequest{Observation: new(pageObservation())}); !errors.Is(err, agent.ErrDenied) {
				t.Fatal(err)
			}
		})
	}
}

func TestBrowserProgressRenewalAndProof(t *testing.T) {
	l, r, plan := testTab(t)
	ctx := t.Context()
	id := r.Task.ID
	first, err := l.s.PairTab(ctx, l.p, id, plan)
	if err != nil || l.get(t, id).Browser.Phase != "issued" {
		t.Fatal(err)
	}
	l.s.now = func() time.Time { return time.UnixMilli(first.Deadline) }
	if l.get(t, id).Browser.Phase != "expired" {
		t.Fatal("stale code")
	}
	fresh, err := l.s.PairTab(ctx, l.p, id, plan)
	if err != nil || fresh.Secret == first.Secret {
		t.Fatal(err)
	}
	site := TabRequest{Site: "portal.example"}
	if _, err = l.s.Tab(ctx, first.Secret, "connect", site); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	active, err := l.s.Tab(ctx, fresh.Secret, "connect", site)
	if err != nil || l.get(t, id).Browser.Phase != "active" {
		t.Fatal(err)
	}
	for i, o := range []browser.Observation{pageObservation(), {Op: "click", Code: "hidden"}} {
		if _, err = l.s.Tab(ctx, active.Secret, "take", TabRequest{Index: i}); err != nil {
			t.Fatal(err)
		}
		state := l.get(t, id).Browser
		if !state.InFlight || state.Completed != i || state.Count != 2 {
			t.Fatal(state)
		}
		if _, err = l.s.Tab(ctx, active.Secret, "ack", TabRequest{Index: i, Observation: &o}); err != nil {
			t.Fatal(err)
		}
	}
	if l.get(t, id).Browser != nil || l.drain(t) != 1 || l.get(t, id).Next.Reason != "browser_hidden" {
		t.Fatal("partial evidence became success")
	}
	// Even replacing the browser row and its checksum cannot silently
	// change what a previously committed trace and checkpoint attest to.
	obs := pageObservation()
	obs.Metrics["width"] = 1201
	forged, _ := encode(tabJob{ID: id, Version: 1, Results: browser.Evidence{obs}})
	if _, err = l.s.db.ExecContext(ctx, "UPDATE browser_jobs SET body=?,checksum=? WHERE run_id=?", forged, digest(forged), id); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Replay(ctx, l.p, id); !errors.Is(err, ErrCorrupt) {
		t.Fatal("accepted changed proof", err)
	}
}

func TestBrowserCannotEscapeWorkflow(t *testing.T) {
	l, r, plan := testTab(t)
	ctx := t.Context()
	w := l.graph(t, orchestration.Spec{Tasks: []orchestration.Task{
		{Name: "first", Input: r.Task.Input}, {Name: "later", Needs: []string{"first"}, Input: r.Task.Input},
	}})
	if _, err := l.s.PairTab(ctx, l.p, w.Tasks[1].RunID, plan); !errors.Is(err, ErrConflict) {
		t.Fatal("premature pairing", err)
	}
	link, err := l.s.PairTab(ctx, l.p, w.Tasks[0].RunID, plan)
	if err != nil {
		t.Fatal(err)
	}
	active, err := l.s.Tab(ctx, link.Secret, "connect", TabRequest{Site: r.Task.Input.Ref})
	if err != nil || l.view(t, w.ID).Tasks[0].Browser.Phase != "active" {
		t.Fatal(err)
	}
	if _, err = l.s.CommandWorkflow(ctx, l.p, w.ID, "pause", w.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Tab(ctx, active.Secret, "take", TabRequest{}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = l.s.Tab(ctx, active.Secret, "stop", TabRequest{}); err != nil {
		t.Fatal(err)
	}
	if l.get(t, w.Tasks[0].RunID).Next.Status != agent.Cancelled {
		t.Fatal("stop while paused")
	}
}
