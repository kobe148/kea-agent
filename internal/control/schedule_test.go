package control

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

func (l *lab) other(t *testing.T, tenant string) Principal {
	t.Helper()
	token := rand.Text()
	account := l.account
	account.Owner.Tenant = tenant
	account.TokenHash = TokenHash(token)
	if err := l.a.Replace([]Account{l.account, account}); err != nil {
		t.Fatal(err)
	}
	p, err := l.a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A tenant that fills its own queue cannot block idempotent retries or the
// next tenant. Waiting for clarification also occupies a slot.
func TestAdmissionOrder(t *testing.T) {
	l := newLab(t, nil)
	l.s.limits.Pending = 3
	l.s.limits.TenantPending = 2
	ctx := t.Context()
	other := l.other(t, "b")
	l.submit(t, "a", full())
	waiting := l.submit(t, "b", agent.Input{Skill: "reconcile", Ref: "order-42"})
	if _, _, err := l.s.Submit(ctx, l.p, "new", full()); !errors.Is(err, agent.ErrLimit) {
		t.Fatal(err)
	}
	if _, created, err := l.s.Submit(ctx, l.p, "a", full()); err != nil || created {
		t.Fatal("duplicate rejected")
	}
	if _, _, err := l.s.Submit(ctx, other, "a", full()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.s.Submit(ctx, other, "b", full()); !errors.Is(err, agent.ErrLimit) {
		t.Fatal(err)
	}
	if _, err := l.s.Cancel(ctx, l.p, waiting.Task.ID, 1); err != nil {
		t.Fatal(err)
	}
	l.submit(t, "new", full())
}

func TestLeastRecentlyServedTenant(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	l.s.limits.TenantActive = 2
	l.s.limits.Active = 3
	other := l.other(t, "b")
	for _, k := range []string{"a", "b", "c", "d"} {
		l.submit(t, k, full())
	}
	for _, k := range []string{"a", "b"} {
		if _, _, err := l.s.Submit(ctx, other, k, full()); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"demo", "b", "demo"} {
		r, ok, err := l.s.claim(ctx)
		if err != nil || !ok || r.Task.Owner.Tenant != want {
			t.Fatalf("want %s got %s (%v)", want, r.Task.Owner.Tenant, err)
		}
	}
	if _, ok, err := l.s.claim(ctx); err != nil || ok {
		t.Fatal("global race", ok, err)
	}
	l.s.limits.Active = 6
	if r, ok, err := l.s.claim(ctx); err != nil || !ok || r.Task.Owner.Tenant != "b" {
		t.Fatal("tenant limit bypass", r, ok, err)
	}
	if _, ok, err := l.s.claim(ctx); err != nil || ok {
		t.Fatal("tenant cap violated", ok, err)
	}
}

func TestIndependentConnectionsRespectSharedLimit(t *testing.T) {
	l := newLab(t, nil)
	l.s.limits.Active = 1
	l.s.limits.TenantActive = 1
	ctx := t.Context()
	peer, err := OpenWithLimits(ctx, l.path, l.a, l.s.engine, l.s.limits)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	l.submit(t, "one", full())
	l.submit(t, "two", full())
	var got atomic.Int32
	var wg sync.WaitGroup
	for _, server := range []*Service{l.s, peer} {
		wg.Go(func() {
			_, ok, err := server.claim(ctx)
			if err != nil {
				t.Error(err)
			}
			if ok {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 {
		t.Fatal(got.Load())
	}
}

func TestReserveBeforeModelAndAcrossRestart(t *testing.T) {
	l := newLab(t, nil)
	e := l.s.engine
	e.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		t.Fatal("provider called above budget")
		return agent.Choice{}, nil
	})
	l.s.engine = e
	ctx := t.Context()
	now := time.Unix(1000, 0)
	l.s.now = func() time.Time { return now }
	limits := DefaultLimits()
	limits.RunUnits = 9
	l.s.limits = limits
	r := l.submit(t, "budget", full())
	lease, ok, err := l.s.claim(ctx)
	if err != nil || !ok || lease.Units != 9 {
		t.Fatal(lease, err)
	}
	// Simulate death after the external provider might already have billed us.
	now = now.Add(l.s.lease)
	if err = l.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithLimits(ctx, l.path, l.a, e, limits)
	if err != nil {
		t.Fatal(err)
	}
	l.s = reopened
	l.s.now = func() time.Time { return now }
	if l.drain(t) != 1 {
		t.Fatal("unexpected attempts")
	}
	end := l.get(t, r.Task.ID)
	if end.Units != 9 || end.Attempts != 1 || end.Next.Reason != "budget_exhausted" {
		t.Fatal(end)
	}
}

func TestDailyBudgetAndExpiry(t *testing.T) {
	l := newLab(t, nil)
	now := time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)
	l.s.now = func() time.Time { return now }
	l.s.limits.DailyUnits = 3
	l.submit(t, "first", full())
	l.drain(t)
	second := l.submit(t, "second", full())
	l.drain(t)
	if got := l.get(t, second.Task.ID); got.Next.Reason != "budget_exhausted" || got.Attempts != 0 {
		t.Fatal(got)
	}
	waiting := l.submit(t, "waiting", agent.Input{Skill: "reconcile", Ref: "order-42"})
	now = now.Add(time.Hour)
	third := l.submit(t, "third", full())
	l.drain(t)
	if l.get(t, third.Task.ID).Next.Status != agent.Done || l.get(t, waiting.Task.ID).Next.Reason != "expired" {
		t.Fatal("UTC reset or expiry failed")
	}
}
