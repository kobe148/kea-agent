package control

import (
	"context"
	"errors"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestReplayOfflineIncludesInterruptedLease(t *testing.T) {
	reads := 0
	l := newLab(t, func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		reads++
		return skills.SampleAmounts(ctx, q)
	})
	plans := 0
	l.s.engine.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		plans++
		return agent.Choice{Model: "p", Tool: "page", Attempts: 2, InputTokens: 10, OutputTokens: 2,
			Calls: []agent.ModelCall{{Model: "failed", Code: "unavailable"}, {Model: "p", InputTokens: 10, OutputTokens: 2, Estimated: new(int64(44))}}}, nil
	})
	run := l.submit(t, "one", full())
	ctx := t.Context()
	if _, ok, err := l.s.claim(ctx); !ok || err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.db.Exec("UPDATE runs SET lease_ms=0 WHERE id=?", run.Task.ID); err != nil {
		t.Fatal(err)
	}
	l.drain(t)
	tr, err := l.s.Replay(ctx, l.p, run.Task.ID)
	if err != nil || len(tr.Spans) != 4 || tr.Spans[0].State != "superseded" || tr.Spans[1].State != "committed" ||
		tr.Decision.Reason != "page_api_gap" || tr.Meter.Estimate != 44 || tr.Meter.Unsettled != 1 || tr.Meter.Unpriced != 1 || tr.Meter.Attempts != 2 {
		t.Fatal(tr, err)
	}
	if reads != 3 || plans != 1 {
		t.Fatal("replay caused external I/O")
	}
}

func TestReplayRejectsModifiedHistory(t *testing.T) {
	for name, statement := range map[string]string{
		"removed": "DELETE FROM events WHERE seq=3",
		"last":    "DELETE FROM events WHERE seq=(SELECT max(seq) FROM events)",
		"clock":   "UPDATE events SET at_ms=0 WHERE seq=4",
		"charge":  "UPDATE reservations SET units=0",
		"trace":   "UPDATE trace_heads SET checksum='broken'",
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, nil)
			r := l.submit(t, "x", full())
			l.drain(t)
			if _, err := l.s.db.Exec(statement); err != nil {
				t.Fatal(err)
			}
			if _, err := l.s.Replay(t.Context(), l.p, r.Task.ID); !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
		})
	}
}

func TestMetricsSeparateTerminalAndVisible(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	l.submit(t, "a", full())
	bad := full()
	bad.Reported = new(int64(1))
	l.submit(t, "b", bad)
	waiting := agent.Input{Skill: "reconcile", Ref: "order-42"}
	l.submit(t, "c", waiting)
	cancelled := l.submit(t, "d", waiting)
	if _, err := l.s.Cancel(ctx, l.p, cancelled.Task.ID, 1); err != nil {
		t.Fatal(err)
	}
	l.drain(t)
	m, err := l.s.Metrics(ctx, l.p)
	if err != nil || m.Sample != 4 || m.Terminal != 3 || m.Statuses[agent.Done] != 1 || m.Statuses[agent.Review] != 1 ||
		m.Statuses[agent.Waiting] != 1 || m.Statuses[agent.Cancelled] != 1 || m.Units != 5 {
		t.Fatal(m, err)
	}
	other := l.other(t, "b")
	if m, err = l.s.Metrics(ctx, other); err != nil || m.Sample != 0 {
		t.Fatal(m, err)
	}
	acc := l.account
	acc.Read = nil
	if err := l.a.Replace([]Account{acc}); err != nil {
		t.Fatal(err)
	}
	if m, err = l.s.Metrics(ctx, l.p); err != nil || m.Sample != 0 {
		t.Fatal(m, err)
	}
}

func TestPlanFailureTraceDropsUnexpectedToolName(t *testing.T) {
	l := newLab(t, nil)
	l.s.engine.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		return agent.Choice{Tool: "private-data", Attempts: 1}, nil
	})
	r := l.submit(t, "x", full())
	l.drain(t)
	tr, err := l.s.Replay(t.Context(), l.p, r.Task.ID)
	if err != nil || tr.Decision.Reason != "provider_error" || len(tr.Spans) != 1 {
		t.Fatal(tr, err)
	}
	plan := tr.Spans[0].Events[1]
	if plan.Kind != "plan.failed" || plan.Tool != "" || tr.Meter.Unpriced != 1 {
		t.Fatal(tr)
	}
}

// Simulate the immediately preceding on-disk format. Only an explicit
// version-zero migration may establish a new checksum baseline.
func TestLegacyTraceMigration(t *testing.T) {
	l := newLab(t, nil)
	r := l.submit(t, "migrate", full())
	l.drain(t)
	if _, err := l.s.db.Exec("DROP TABLE trace_heads; PRAGMA user_version=0"); err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		e := l.s.engine
		if err := l.s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err := Open(t.Context(), l.path, l.a, e)
		if err != nil {
			t.Fatal(err)
		}
		l.s = s
	}
	reopen()
	if _, err := l.s.Replay(t.Context(), l.p, r.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.db.Exec("DELETE FROM trace_heads"); err != nil {
		t.Fatal(err)
	}
	reopen()
	if _, err := l.s.Replay(t.Context(), l.p, r.Task.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
}
