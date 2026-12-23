package agent_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// Three interchangeable sources let a test force a model decision twice,
// followed by a single mandatory read that must bypass the provider.
func setup(t *testing.T, onRead func(*agent.Fact)) (agent.Engine, agent.Task) {
	t.Helper()
	names := []string{"a", "b", "c"}
	var tools []agent.Tool
	for _, name := range names {
		tools = append(tools, agent.Tool{Name: name, Description: "read test value", Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
			f := agent.Fact{Tenant: q.Owner.Tenant, Ref: q.Input.Ref, Window: q.Input.Window, Tool: name, Source: name, Values: map[string]string{"value": "ok"}}
			if onRead != nil {
				onRead(&f)
			}
			return f, nil
		}, Validate: func(q agent.Query, f agent.Fact) error {
			if f.Source != name || f.Values["value"] != "ok" {
				return agent.ErrEvidence
			}
			return nil
		}})
	}
	sk := agent.Skill{Name: "compare", Edition: "v1", Tools: names, Validate: func(agent.Input) error { return nil },
		Decide: func(_ agent.Input, p []agent.Step) agent.Decision {
			options := slices.Clone(names)
			for _, s := range p {
				options = slices.DeleteFunc(options, func(n string) bool { return n == s.Fact.Tool })
			}
			if len(options) == 0 {
				return agent.Decision{Status: agent.Done, Reason: "verified"}
			}
			return agent.Decision{Status: agent.Ready, Role: "reader", Options: options}
		}}
	r, err := agent.NewRegistry(tools, []agent.Skill{sk})
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.Start("run", agent.Owner{Tenant: "a", Actor: "user"}, agent.Input{Skill: "compare", Ref: "order", Window: "today"})
	if err != nil {
		t.Fatal(err)
	}
	return agent.Engine{Registry: r}, task
}

func TestOrderedStreamAndReplay(t *testing.T) {
	calls, reads := 0, 0
	e, task := setup(t, func(*agent.Fact) { reads++ })
	e.Provider = agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
		if len(p.History) != calls {
			t.Fatal("incorrect context")
		}
		calls++
		return agent.Choice{Tool: p.Allowed[len(p.Allowed)-1]}, nil
	})
	var events []string
	got, err := e.Run(t.Context(), task, func(_ context.Context, v agent.Event) error {
		events = append(events, v.Kind)
		return nil
	})
	want := []string{"step.started", "plan.completed", "tool.started", "tool.finished", "step.verified"}
	if err != nil || got.Next.Status != agent.Done || calls != 2 || reads != 3 || !slices.Equal(events, slices.Repeat(want, 3)) {
		t.Fatalf("result=%+v, err=%v events=%v", got, err, events)
	}
	if got.Task.Steps[0].Fact.Tool != "c" || got.Task.Steps[2].By != "forced" {
		t.Fatal("incorrect action path")
	}
	if _, err = e.Registry.Replay(got.Task); err != nil || reads != 3 || calls != 2 {
		t.Fatal("replay must be offline")
	}
	got.Task.Steps[1] = got.Task.Steps[0]
	if _, err = e.Registry.Replay(got.Task); !errors.Is(err, agent.ErrEvidence) {
		t.Fatal("duplicate accepted")
	}
}

func TestRetainVerifiedPrefix(t *testing.T) {
	e, task := setup(t, nil)
	e.Provider = agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
		if len(p.History) == 0 {
			return agent.Choice{Tool: "b"}, nil
		}
		return agent.Choice{}, agent.ErrUnavailable
	})
	got, err := e.Run(t.Context(), task, nil)
	if !errors.Is(err, agent.ErrUnavailable) || len(got.Task.Steps) != 1 || got.Next.Status != agent.Ready {
		t.Fatal(got, err)
	}
	e.Fallback = true
	got, err = e.Run(t.Context(), got.Task, nil)
	if err != nil || got.Task.Steps[1].By != "fallback" || got.Next.Status != agent.Done {
		t.Fatal(got, err)
	}
}

func TestPlannerCannotExtendPermissions(t *testing.T) {
	e, task := setup(t, func(*agent.Fact) { t.Fatal("unexpected tool invocation") })
	e.Fallback = true
	e.Provider = agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
		p.Allowed[0] = "shell"
		return agent.Choice{Tool: "shell"}, nil
	})
	if _, err := e.Advance(t.Context(), task, nil); !errors.Is(err, agent.ErrProvider) {
		t.Fatal(err)
	}
}

func TestRejectMismatchedReceipts(t *testing.T) {
	for name, tamper := range map[string]func(*agent.Fact){
		"tenant": func(f *agent.Fact) { f.Tenant = "b" },
		"ref":    func(f *agent.Fact) { f.Ref = "" }, "window": func(f *agent.Fact) { f.Window = "yesterday" },
		"source": func(f *agent.Fact) { f.Source = "wrong" }, "tool": func(f *agent.Fact) { f.Tool = "c" },
		"payload": func(f *agent.Fact) { delete(f.Values, "value") },
	} {
		t.Run(name, func(t *testing.T) {
			e, task := setup(t, tamper)
			got, err := e.Run(t.Context(), task, nil)
			if !errors.Is(err, agent.ErrEvidence) || len(got.Task.Steps) > 0 {
				t.Fatal(got, err)
			}
		})
	}
}

func TestFailClosed(t *testing.T) {
	t.Run("revocation during read", func(t *testing.T) {
		revoked := false
		e, task := setup(t, func(*agent.Fact) { revoked = true })
		e.Gate = func(context.Context, agent.Query) error {
			if revoked {
				return agent.ErrDenied
			}
			return nil
		}
		if _, err := e.Advance(t.Context(), task, nil); !errors.Is(err, agent.ErrDenied) {
			t.Fatal(err)
		}
	})
	t.Run("stream abort", func(t *testing.T) {
		e, task := setup(t, func(*agent.Fact) { t.Fatal("read after disconnect") })
		_, err := e.Advance(t.Context(), task, func(context.Context, agent.Event) error { return context.Canceled })
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		e, task := setup(t, func(*agent.Fact) { t.Fatal("read after timeout") })
		e.Timeout = time.Millisecond
		e.Fallback = true
		e.Provider = agent.ProviderFunc(func(ctx context.Context, p agent.Prompt) (agent.Choice, error) {
			<-ctx.Done()
			return agent.Choice{}, agent.ErrUnavailable
		})
		if _, err := e.Advance(t.Context(), task, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestRegistryRejectsDuplicateAndMissingBindings(t *testing.T) {
	tool := agent.Tool{Name: "read", Description: "read test", Read: func(context.Context, agent.Query) (agent.Fact, error) { return agent.Fact{}, nil }, Validate: func(agent.Query, agent.Fact) error { return nil }}
	if _, err := agent.NewRegistry([]agent.Tool{tool, tool}, nil); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal(err)
	}
	skill := agent.Skill{Name: "demo", Edition: "v1", Tools: []string{"unknown"}, Validate: func(agent.Input) error { return nil }, Decide: func(agent.Input, []agent.Step) agent.Decision { return agent.Decision{} }}
	if _, err := agent.NewRegistry([]agent.Tool{tool}, []agent.Skill{skill}); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal(err)
	}
}

// Both sources are legal next actions. Replaying the returned source alone
// cannot tell whether the receipt came from the selected reader.
func TestReceiptMustMatchChosenTool(t *testing.T) {
	e, task := setup(t, func(f *agent.Fact) { f.Tool, f.Source = "a", "a" })
	e.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		return agent.Choice{Tool: "b"}, nil
	})
	got, err := e.Advance(t.Context(), task, nil)
	if !errors.Is(err, agent.ErrEvidence) || len(got.Task.Steps) != 0 {
		t.Fatalf("accepted a receipt for a different candidate: %v, %v", got, err)
	}
}

func TestInvalidMeteringCannotEnterTrace(t *testing.T) {
	for _, c := range []agent.Choice{
		{Tool: "b", Attempts: 3},
		{Tool: "b", Attempts: 1, RequestBytes: -1},
		{Tool: "b", Attempts: 1, RequestBytes: 1<<20 + 1},
		{Tool: "b", Attempts: 1, Calls: []agent.ModelCall{{RequestBytes: 900}}},
		{Tool: "b", Calls: []agent.ModelCall{{}}},
		{Tool: "b", Attempts: 1, Calls: []agent.ModelCall{{Estimated: new(int64(-1))}}},
		{Tool: "b", InputTokens: 1 << 60},
	} {
		e, task := setup(t, func(*agent.Fact) { t.Error("unexpected read") })
		e.Provider = agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) { return c, nil })
		_, err := e.Advance(t.Context(), task, func(_ context.Context, ev agent.Event) error {
			if len(ev.Calls) > 0 || ev.Attempts > 2 || ev.InputTokens > 1<<25 {
				t.Error("invalid metadata escaped to the event sink")
			}
			return nil
		})
		if !errors.Is(err, agent.ErrProvider) {
			t.Errorf("accepted malformed provider accounting: %v", c)
		}
	}
}
