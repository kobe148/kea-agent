package control

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

type lab struct {
	s       *Service
	path    string
	a       *Access
	account Account
	p       Principal
	token   string
}

func newLab(t *testing.T, read skills.Reader) *lab {
	t.Helper()
	if read == nil {
		read = skills.SampleAmounts
	}
	r, err := skills.Registry(skills.Reconcile(read))
	if err != nil {
		t.Fatal(err)
	}
	return withRegistry(t, r, []Resource{{"reconcile", "order-42"}, {"reconcile", "order-43"}})
}

func withRegistry(t *testing.T, r *agent.Registry, grants []Resource) *lab {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	l := &lab{a: &Access{}, token: rand.Text(), path: filepath.Join(dir, "state.sqlite")}
	l.account = Account{Owner: agent.Owner{Tenant: "demo", Actor: "owner"}, TokenHash: TokenHash(l.token), Read: grants}
	if err := l.a.Replace([]Account{l.account}); err != nil {
		t.Fatal(err)
	}
	var err error
	l.p, err = l.a.Authenticate(l.token)
	if err != nil {
		t.Fatal(err)
	}
	l.s, err = Open(t.Context(), l.path, l.a, agent.Engine{Registry: r})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.s.Close() })
	return l
}

func full() agent.Input {
	return agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))}
}
func (l *lab) submit(t *testing.T, key string, in agent.Input) Run {
	t.Helper()
	r, created, err := l.s.Submit(t.Context(), l.p, key, in)
	if err != nil || !created {
		t.Fatalf("submit: created=%v err=%v", created, err)
	}
	return r
}

func (l *lab) get(t *testing.T, id string) Run {
	t.Helper()
	r, err := l.s.Get(t.Context(), l.p, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (l *lab) drain(t *testing.T) int {
	t.Helper()
	for n := range 100 {
		found, err := l.s.WorkOne(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return n
		}
	}
	t.Fatal("unbounded loop")
	return 0
}

func TestSubmitAmendAndResume(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	input := agent.Input{Skill: "reconcile", Ref: "order-42"}
	r := l.submit(t, "complaint", input)
	if r.Next.Status != agent.Waiting || l.drain(t) != 0 {
		t.Fatal("expected clarification")
	}
	if _, _, err := l.s.Submit(ctx, l.p, "complaint", full()); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	a := Amendment{Version: 1, Window: full().Window, Reported: full().Reported}
	if _, err := l.s.Amend(ctx, l.p, r.Task.ID, a); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Amend(ctx, l.p, r.Task.ID, a); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if ok, err := l.s.WorkOne(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e := l.s.engine
	if err := l.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, l.path, l.a, e)
	if err != nil {
		t.Fatal(err)
	}
	l.s = reopened
	if n := l.drain(t); n != 2 {
		t.Fatalf("expected only two remaining reads, got %d", n)
	}
	end, created, err := l.s.Submit(ctx, l.p, "complaint", input)
	if err != nil || created || end.Task.ID != r.Task.ID || end.Version != 5 || end.Next.Reason != "page_api_gap" || end.Attempts != 3 {
		t.Fatal(end, err)
	}
	events, status, err := l.s.Events(ctx, l.p, r.Task.ID, 1)
	if err != nil || status != agent.Done || len(events) != 22 || events[0].Seq != 2 || events[len(events)-1].Event.Kind != "step.committed" {
		t.Fatal(len(events), status, err)
	}
}

func TestConcurrentDuplicate(t *testing.T) {
	l := newLab(t, nil)
	var wg sync.WaitGroup
	var created atomic.Int32
	for range 24 {
		wg.Go(func() {
			_, fresh, err := l.s.Submit(t.Context(), l.p, "same", full())
			if err != nil {
				t.Error(err)
			}
			if fresh {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 || l.drain(t) != 3 {
		t.Fatal("duplicate execution")
	}
}

func TestExpiredWorkerCannotAppendOrCommit(t *testing.T) {
	l := newLab(t, nil)
	now := time.Unix(1000, 0)
	l.s.now = func() time.Time { return now }
	r := l.submit(t, "lease", full())
	ctx := t.Context()
	stale, ok, err := l.s.claim(ctx)
	if !ok || err != nil {
		t.Fatal(stale, err)
	}
	tr, err := l.s.engine.Advance(ctx, stale.Task, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err = l.s.claim(ctx); ok || err != nil {
		t.Fatal("claimed live lease")
	}
	now = now.Add(l.s.lease)
	if err = l.s.finish(ctx, stale, tr, nil); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	successor, ok, err := l.s.claim(ctx)
	if !ok || err != nil || successor.Attempts != 2 {
		t.Fatal(successor, err)
	}
	if err = l.s.progress(ctx, stale, &agent.Event{Kind: "stale"}); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	if err = l.s.finish(ctx, stale, tr, nil); !errors.Is(err, ErrLease) {
		t.Fatal(err)
	}
	if err = l.s.finish(ctx, successor, tr, nil); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("accepted a result without a live trace", err)
	}
	tr, err = l.s.engine.Advance(ctx, successor.Task, func(ctx context.Context, ev agent.Event) error { return l.s.progress(ctx, successor, &ev) })
	if err != nil {
		t.Fatal(err)
	}
	if err = l.s.finish(ctx, successor, tr, nil); err != nil {
		t.Fatal(err)
	}
	if l.drain(t) != 2 || l.get(t, r.Task.ID).Attempts != 4 {
		t.Fatal("recovery failed")
	}
}

func TestIdentityAndRevocation(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	r := l.submit(t, "same", full())
	for _, other := range []agent.Owner{{Tenant: "demo", Actor: "other"}, {Tenant: "other", Actor: "owner"}} {
		token := rand.Text()
		acc := Account{Owner: other, TokenHash: TokenHash(token), Read: l.account.Read}
		if err := l.a.Replace([]Account{l.account, acc}); err != nil {
			t.Fatal(err)
		}
		p, err := l.a.Authenticate(token)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.s.Get(ctx, p, r.Task.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, _, err = l.s.Events(ctx, p, r.Task.ID, 0); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = l.s.Cancel(ctx, p, r.Task.ID, 1); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if err := l.a.Replace(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Get(ctx, l.p, r.Task.ID); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if l.drain(t) != 1 {
		t.Fatal("expected halted execution")
	}
	if err := l.a.Replace([]Account{l.account}); err != nil {
		t.Fatal(err)
	}
	got := l.get(t, r.Task.ID)
	if got.Next.Reason != "access_denied" || got.Attempts != 0 {
		t.Fatal(got)
	}
}

func TestCancellationDuringIO(t *testing.T) {
	for _, mode := range []string{"cancel", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			l := newLab(t, func(ctx context.Context, q agent.Query) (agent.Fact, error) {
				close(entered)
				select {
				case <-release:
					return skills.SampleAmounts(ctx, q)
				case <-ctx.Done():
					return agent.Fact{}, ctx.Err()
				}
			})
			r := l.submit(t, "change", full())
			done := make(chan error, 1)
			go func() { _, err := l.s.WorkOne(t.Context()); done <- err }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatal(err)
			case <-time.After(3 * time.Second):
				t.Fatal("read did not start")
			}
			if mode == "cancel" {
				if _, err := l.s.Cancel(t.Context(), l.p, r.Task.ID, 1); err != nil {
					t.Fatal(err)
				}
			} else if err := l.a.Replace(nil); err != nil {
				t.Fatal(err)
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := l.a.Replace([]Account{l.account}); err != nil {
				t.Fatal(err)
			}
			got := l.get(t, r.Task.ID)
			if len(got.Task.Steps) != 0 || got.Next.Reason != map[string]string{"cancel": "cancelled", "revoke": "access_denied"}[mode] {
				t.Fatal(got)
			}
		})
	}
}

func TestCorruptionDoesNotStarveQueue(t *testing.T) {
	l := newLab(t, nil)
	bad := l.submit(t, "bad", full())
	good := l.submit(t, "good", full())
	if _, err := l.s.db.Exec("UPDATE runs SET task=? WHERE id=?", []byte("{}"), bad.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Get(t.Context(), l.p, bad.Task.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
	if l.drain(t) != 4 || l.get(t, good.Task.ID).Next.Status != agent.Done {
		t.Fatal("damaged first row blocked the queue")
	}
}
