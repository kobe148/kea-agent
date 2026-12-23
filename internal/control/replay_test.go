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
		return agent.Choice{Model: "p", Tool: "page", Attempts: 2, RequestBytes: 1150, InputTokens: 10, OutputTokens: 2,
			Calls: []agent.ModelCall{{Model: "failed", Code: "unavailable", RequestBytes: 550}, {Model: "p", RequestBytes: 600, InputTokens: 10, OutputTokens: 2, Estimated: new(int64(44))}}}, nil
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
		tr.Decision.Reason != "page_api_gap" || tr.Meter.Estimate != 44 || tr.Meter.PromptBytes <= 0 || tr.Meter.RequestBytes != 1150 || tr.Meter.Unsettled != 1 || tr.Meter.Unpriced != 1 || tr.Meter.Attempts != 2 {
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

func TestOneReceiptCannotReplaceAnother(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	r := l.submit(t, "substitute", full())
	lease, ok, err := l.s.claim(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	tr, err := l.s.engine.Advance(ctx, lease.Task, func(c context.Context, v agent.Event) error { return l.s.progress(c, lease, &v) })
	if err != nil {
		t.Fatal(err)
	}
	// Same tool, time, unit and legal value. Only the receipt link differs.
	tr.Task.Steps[0].Fact.Values["amount"] = "250"
	if err = l.s.finish(ctx, lease, tr, nil); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("substituted before commit", err)
	}
	tr.Task.Steps[0].Fact.Values["amount"] = "200"
	if err = l.s.finish(ctx, lease, tr, nil); err != nil {
		t.Fatal(err)
	}
	l.drain(t)
	final := l.get(t, r.Task.ID)
	// Simulate restoring a different checkpoint with its own valid checksum.
	final.Task.Steps[0].Fact.Values["amount"] = "250"
	final.Task.Steps[2].Fact.Values["amount"] = "250" // preserves status and reason as well
	raw, _ := encode(final.Task)
	if _, err = l.s.db.Exec("UPDATE runs SET task=?,checksum=? WHERE id=?", raw, digest(raw), r.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Get(ctx, l.p, r.Task.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatal("substituted after commit", err)
	}
}

func TestTicketIdentityIsBoundToTrace(t *testing.T) {
	l := pending(t)
	if _, err := l.s.Resolve(t.Context(), l.reviewer, l.id, l.vote); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.db.Exec("UPDATE tickets SET id='different'"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Get(t.Context(), l.p, l.id); !errors.Is(err, ErrCorrupt) {
		t.Fatal("replacement ticket accepted", err)
	}
}

// Memory and mutation paths must be at least as strict as reading the task.
// A partial restore can leave a valid checkpoint with a missing event.
func TestPartialHistoryCannotBeUsed(t *testing.T) {
	for _, mode := range []string{"amend", "cancel", "memory"} {
		t.Run(mode, func(t *testing.T) {
			l := newLab(t, nil)
			in := full()
			in.Thread = "investigation"
			if mode == "amend" {
				in.Window = ""
			}
			r := l.submit(t, "old", in)
			if mode == "memory" {
				l.drain(t)
			}
			if _, err := l.s.db.Exec("DELETE FROM events WHERE seq=1"); err != nil {
				t.Fatal(err)
			}
			var err error
			switch mode {
			case "amend":
				_, err = l.s.Amend(t.Context(), l.p, r.Task.ID, Amendment{Version: 1, Window: full().Window})
			case "cancel":
				_, err = l.s.Cancel(t.Context(), l.p, r.Task.ID, 1)
			case "memory":
				in.Window, in.ReuseWindow = "", true
				_, _, err = l.s.Submit(t.Context(), l.p, "new", in)
			}
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("accepted a broken history: %v", err)
			}
		})
	}
}

func TestStopReasonMustMatchJournal(t *testing.T) {
	l := newLab(t, func(context.Context, agent.Query) (agent.Fact, error) {
		return agent.Fact{}, agent.ErrUnavailable
	})
	r := l.submit(t, "failed", full())
	l.drain(t)
	if _, err := l.s.db.Exec("UPDATE runs SET stop='access_denied'"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Get(t.Context(), l.p, r.Task.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("altered failure reason accepted: %v", err)
	}
}

func TestDatabaseConnectionSettings(t *testing.T) {
	l := newLab(t, nil)
	// Read the effective settings, not just the driver parameters. Losing
	// them during a driver change would weaken crash and cross-handle tests.
	for setting, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "busy_timeout": "3000"} {
		var got string
		if err := l.s.db.QueryRow("PRAGMA " + setting).Scan(&got); err != nil || got != want {
			t.Errorf("%s=%q want %q, err=%v", setting, got, want, err)
		}
	}
}

func TestAdapterPanicStopsOnlyOneTask(t *testing.T) {
	for _, at := range []string{"planner", "reader"} {
		t.Run(at, func(t *testing.T) {
			first := true
			l := newLab(t, func(ctx context.Context, q agent.Query) (agent.Fact, error) {
				if at == "reader" && first {
					first = false
					panic("private upstream body")
				}
				return skills.SampleAmounts(ctx, q)
			})
			l.s.engine.Fallback = true
			l.s.engine.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
				if at == "planner" && first {
					first = false
					panic("private upstream body")
				}
				return agent.Choice{Tool: "api", Attempts: 1}, nil
			})
			bad := l.submit(t, "first", full())
			l.drain(t)
			tr, err := l.s.Replay(t.Context(), l.p, bad.Task.ID)
			if err != nil || tr.Decision.Status != agent.Review || tr.Decision.Reason != "adapter_panic" ||
				tr.Meter.Fallbacks != 0 || (tr.Meter.Unsettled == 1) != (at == "planner") {
				t.Fatal(tr, err)
			}
			var leaked int
			if err := l.s.db.QueryRow("SELECT count(*) FROM events WHERE instr(event,'private upstream body')>0").Scan(&leaked); err != nil || leaked != 0 {
				t.Fatal("exception contents entered trace", err)
			}
			next := l.submit(t, "second", full())
			l.drain(t)
			if l.get(t, next.Task.ID).Next.Status != agent.Done {
				t.Fatal("next task did not recover")
			}
		})
	}
}
