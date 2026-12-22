package control

import (
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

type reviewLab struct {
	*lab
	id       string
	approver Account
	reviewer Principal
	offer    Proposal
	vote     Vote
}

func pending(t *testing.T) *reviewLab {
	t.Helper()
	b, err := skills.Incident(skills.SampleIncidents())
	if err != nil {
		t.Fatal(err)
	}
	r, err := skills.Catalog(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	grant := []Resource{{"incident", "checkout"}}
	l := withRegistry(t, r, grant)
	// A self-approval must fail even if an operator assigned both permissions.
	l.account.Approve = grant
	token := rand.Text()
	acc := Account{Owner: agent.Owner{Tenant: "demo", Actor: "approver"}, TokenHash: TokenHash(token), Approve: grant}
	if err = l.a.Replace([]Account{l.account, acc}); err != nil {
		t.Fatal(err)
	}
	reviewer, err := l.a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	run := l.submit(t, "incident", agent.Input{Skill: "incident", Ref: "checkout", Window: "2026-06-01T12:00:00Z"})
	if l.drain(t) != 4 {
		t.Fatal("expected 4 verified reads")
	}
	offer, err := l.s.Proposal(t.Context(), reviewer, run.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &reviewLab{l, run.Task.ID, acc, reviewer, offer, Vote{Version: offer.Version, Digest: offer.Digest, Decision: "approve"}}
}

func TestDuplicateApprovalsHaveOneEffect(t *testing.T) {
	l := pending(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	receipts := make(chan Receipt, 16)
	for range cap(receipts) {
		wg.Go(func() {
			receipt, err := l.s.Resolve(ctx, l.reviewer, l.id, l.vote)
			if err != nil {
				t.Error(err)
				return
			}
			receipts <- receipt
		})
	}
	wg.Wait()
	close(receipts)
	got := l.get(t, l.id)
	if got.Next.Reason != "ticket_created" || got.Action == nil || got.Action.Ticket == "" || got.Version != 6 {
		t.Fatal(got)
	}
	for r := range receipts {
		if r != *got.Action {
			t.Fatal("different replay receipts")
		}
	}
	var count int
	if err := l.s.db.QueryRow("SELECT count(*) FROM tickets").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err := l.s.Replay(ctx, l.p, l.id); err != nil {
		t.Fatal(err)
	}
	vote := l.vote
	vote.Decision = "reject"
	if _, err := l.s.Resolve(ctx, l.reviewer, l.id, vote); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := l.s.db.Exec("UPDATE tickets SET summary='modified'"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Get(ctx, l.p, l.id); !errors.Is(err, ErrCorrupt) {
		t.Fatal("damaged ticket reported as successful")
	}
}

func TestApprovalGuards(t *testing.T) {
	l := pending(t)
	ctx := t.Context()
	if _, err := l.s.Proposal(ctx, l.p, l.id); !errors.Is(err, ErrNotFound) {
		t.Fatal("self inspection", err)
	}
	if _, err := l.s.Resolve(ctx, l.p, l.id, l.vote); !errors.Is(err, ErrNotFound) {
		t.Fatal("self approval", err)
	}
	if _, err := l.s.Get(ctx, l.reviewer, l.id); !errors.Is(err, ErrNotFound) {
		t.Fatal("reviewer read owner history", err)
	}
	for _, v := range []Vote{{l.vote.Version, "stale", "approve"}, {l.vote.Version - 1, l.vote.Digest, "approve"}} {
		if _, err := l.s.Resolve(ctx, l.reviewer, l.id, v); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	token := rand.Text()
	foreign := l.approver
	foreign.Owner.Tenant = "another"
	foreign.TokenHash = TokenHash(token)
	if err := l.a.Replace([]Account{l.account, l.approver, foreign}); err != nil {
		t.Fatal(err)
	}
	actor, _ := l.a.Authenticate(token)
	if _, err := l.s.Resolve(ctx, actor, l.id, l.vote); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := l.a.Replace([]Account{l.approver}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Resolve(ctx, l.reviewer, l.id, l.vote); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked owner", err)
	}
	if err := l.a.Replace([]Account{l.account, l.approver}); err != nil {
		t.Fatal(err)
	}
	l.s.now = func() time.Time { return time.UnixMilli(l.offer.Expires) }
	if _, err := l.s.Resolve(ctx, l.reviewer, l.id, l.vote); !errors.Is(err, ErrConflict) {
		t.Fatal("expired approval", err)
	}
	l.drain(t)
	if got := l.get(t, l.id); got.Next.Reason != "expired" || got.Action != nil {
		t.Fatal(got)
	}
}

func TestTicketFailureRollsBackVote(t *testing.T) {
	l := pending(t)
	ctx := t.Context()
	_, err := l.s.db.Exec(`CREATE TRIGGER fail_ticket BEFORE INSERT ON tickets BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Resolve(ctx, l.reviewer, l.id, l.vote); err == nil {
		t.Fatal("injected failure reported success")
	}
	var n int
	if err = l.s.db.QueryRow("SELECT count(*) FROM approvals").Scan(&n); err != nil || n != 0 {
		t.Fatal("vote survived failure", n, err)
	}
	if got := l.get(t, l.id); got.Next.Status != agent.Approval || got.Version != l.vote.Version {
		t.Fatal(got)
	}
	l.vote.Decision = "reject"
	receipt, err := l.s.Resolve(ctx, l.reviewer, l.id, l.vote)
	if err != nil || receipt.Ticket != "" || l.get(t, l.id).Next.Reason != "ticket_rejected" {
		t.Fatal(receipt, err)
	}
	if _, err = l.s.Replay(ctx, l.p, l.id); err != nil {
		t.Fatal(err)
	}
}

func TestCancellationInvalidatesProposal(t *testing.T) {
	l := pending(t)
	if _, err := l.s.Cancel(t.Context(), l.p, l.id, l.vote.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Resolve(t.Context(), l.reviewer, l.id, l.vote); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func replaceIncidentExport(t *testing.T, l *lab, rows []skills.IncidentSample) {
	t.Helper()
	b, err := skills.Incident(rows)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := skills.Catalog(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), l.path, l.a, agent.Engine{Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	l.s = s
}

func TestChangedExportCannotAuthorizeAnEffect(t *testing.T) {
	l := pending(t)
	rows := skills.SampleIncidents()
	*rows[1].Errors = 3 // unrelated window
	replaceIncidentExport(t, l.lab, rows)
	if _, err := l.s.Proposal(t.Context(), l.reviewer, l.id); err != nil {
		t.Fatal(err)
	}
	*rows[0].Errors = 0
	replaceIncidentExport(t, l.lab, rows)
	if _, err := l.s.Resolve(t.Context(), l.reviewer, l.id, l.vote); !errors.Is(err, ErrConflict) {
		t.Fatal("old evidence authorized a ticket", err)
	}
	if !l.get(t, l.id).SourceChanged {
		t.Fatal("revision change not visible")
	}
	if _, err := l.s.Replay(t.Context(), l.p, l.id); err != nil {
		t.Fatal("history lost", err)
	}
}

func TestChangedExportCannotMixSteps(t *testing.T) {
	b, _ := skills.Incident(skills.SampleIncidents())
	reg, _ := skills.Catalog(nil, b)
	l := withRegistry(t, reg, []Resource{{"incident", "checkout"}})
	run := l.submit(t, "x", agent.Input{Skill: "incident", Ref: "checkout", Window: "2026-06-01T12:00:00Z"})
	if ok, err := l.s.WorkOne(t.Context()); !ok || err != nil {
		t.Fatal(err)
	}
	rows := skills.SampleIncidents()
	*rows[0].P95MS = 50
	replaceIncidentExport(t, l, rows)
	if l.drain(t) != 1 {
		t.Fatal("continued across revisions")
	}
	got := l.get(t, run.Task.ID)
	if got.Next.Reason != "source_changed" || len(got.Task.Steps) != 1 || got.Units != 1 {
		t.Fatal(got)
	}
}
