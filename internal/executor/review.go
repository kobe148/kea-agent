package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/workspace"
	"github.com/kobe148/kea-agent/skills"
)

const (
	Skill       = "agent_review"
	MaxDuration = 90 * time.Second
)

// Binding is built from an operator-approved source snapshot at startup.
// A reviewer can only process that one object, without arbitrary prompt text.
type Binding struct {
	Tenant, Ref string
	Source      []byte
	Provider    AgentProvider
	Timeout     time.Duration
}

type reviewKey struct{ tenant, ref string }
type review struct {
	Binding
	snapshot string
}

// Bundle is installed even when no external clients are configured. This
// preserves offline replay of historical receipts after disabling a provider.
// Admission requires a nonempty, currently authorized snapshot.
func Bundle(base string, bindings []Binding) (skills.Bundle, error) {
	index := make(map[reviewKey]review)
	for _, b := range bindings {
		key := reviewKey{b.Tenant, b.Ref}
		if b.Provider == nil || (b.Provider.Kind() != "codex" && b.Provider.Kind() != "claude") || b.Provider.Revision() == "" ||
			b.Tenant == "" || b.Ref == "" || index[key].snapshot != "" || len(b.Source) == 0 || len(b.Source) > MaxSource ||
			b.Timeout < time.Second || b.Timeout > MaxDuration {
			return skills.Bundle{}, agent.ErrPolicy
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "snapshot.go", b.Source, parser.SkipObjectResolution); err != nil {
			return skills.Bundle{}, agent.ErrPolicy
		}
		b.Source = slices.Clone(b.Source)
		h := sha256.New()
		h.Write([]byte(b.Provider.Revision() + "\x00" + b.Timeout.String() + "\x00"))
		h.Write(b.Source)
		index[key] = review{Binding: b, snapshot: b.Provider.Kind() + "." + hex.EncodeToString(h.Sum(nil))}
	}
	skill := agent.Skill{Name: Skill, Edition: "1", DataMode: "external", Tools: []string{"read_agent_verdict"},
		Snapshot: func(o agent.Owner, in agent.Input) string { return index[reviewKey{o.Tenant, in.Ref}].snapshot },
		Validate: func(in agent.Input) error {
			if in.Question != "" || in.Window != "" || in.Reported != nil || in.Thread != "" || in.ReuseWindow {
				return agent.ErrInput
			}
			return nil
		}, Decide: decide}
	tool := agent.Tool{Name: skill.Tools[0], Description: "Request one bounded external review", Validate: validate,
		Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
			b := index[reviewKey{q.Owner.Tenant, q.Input.Ref}]
			if b.snapshot == "" || b.snapshot != q.Snapshot {
				return agent.Fact{}, agent.ErrDenied
			}
			v, err := b.collect(ctx, base, q.RunID)
			if err != nil {
				return agent.Fact{}, err
			}
			return agent.Fact{Tenant: q.Owner.Tenant, Ref: q.Input.Ref, Tool: q.Tool, Source: b.Provider.Kind() + "/review-v1",
				Values: map[string]string{"snapshot": b.snapshot, "verdict": v.Verdict, "finding": v.Finding}}, nil
		}}
	return skills.Bundle{Skill: skill, Tools: []agent.Tool{tool}}, nil
}

func Kind(snapshot string) string {
	kind, sum, ok := strings.Cut(snapshot, ".")
	if ok && (kind == "codex" || kind == "claude") && len(sum) == 64 {
		if _, err := hex.DecodeString(sum); err == nil {
			return kind
		}
	}
	return ""
}

func validate(q agent.Query, f agent.Fact) error {
	kind := Kind(q.Snapshot)
	v := Verdict{Verdict: f.Values["verdict"], Finding: f.Values["finding"]}
	if kind == "" || f.Source != kind+"/review-v1" || len(f.Values) != 3 || f.Values["snapshot"] != q.Snapshot || !v.Valid() {
		return agent.ErrEvidence
	}
	return nil
}

func decide(_ agent.Input, steps []agent.Step) agent.Decision {
	if len(steps) == 0 {
		return agent.Decision{Status: agent.Ready, Role: "reviewer", Options: []string{"read_agent_verdict"}}
	}
	values := steps[0].Fact.Values
	switch values["verdict"] {
	case "clear":
		return agent.Decision{Status: agent.Done, Reason: "advisory_clear", Answer: "外部审查未报告问题，仍需项目测试和人工验收。"}
	case "review":
		return agent.Decision{Status: agent.Review, Reason: "advisory_" + values["finding"], Answer: "外部审查提示风险，请核对源码和测试。"}
	default:
		return agent.Decision{Status: agent.Review, Reason: "advisory_unknown", Answer: "外部审查证据不足，需要人工复核。"}
	}
}

// A private context key makes it impossible to start a CLI through a plain
// Engine.Run call. Only the durable worker binds a fenced lifecycle callback.
type lifecycleKey struct{}
type Lifecycle func(context.Context, string) error

func WithLifecycle(ctx context.Context, f Lifecycle) context.Context {
	return context.WithValue(ctx, lifecycleKey{}, f)
}

// collect marks intent before starting a process. Reaping and workspace
// release must continue after the caller cancels, under a short independent
// deadline. These observations cannot change the task's business outcome.
func (b review) collect(ctx context.Context, base, id string) (v Verdict, err error) {
	record, ok := ctx.Value(lifecycleKey{}).(Lifecycle)
	if !ok || record == nil {
		return Verdict{}, agent.ErrDenied
	}
	if err = record(ctx, "allocating"); err != nil {
		return Verdict{}, err
	}
	observe := func(state string) error {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		return record(bounded, state)
	}
	dir, err := workspace.Acquire(base, id)
	if err != nil {
		_ = observe("allocation_failed")
		return Verdict{}, err
	}
	defer func() {
		if dir.Release() != nil {
			_ = observe("cleanup_failed")
			err = agent.ErrUnavailable
		} else if e := observe("released"); e != nil && err == nil {
			err = e
		}
	}()
	if err = record(ctx, "launching"); err != nil {
		_ = observe("not_started")
		return Verdict{}, err
	}
	call, cancel := context.WithTimeout(ctx, b.Timeout)
	defer cancel()
	session, err := b.Provider.Start(call, dir.Dir(), b.Source)
	if err != nil {
		_ = observe("not_started")
		return Verdict{}, err
	}
	if err = record(ctx, "running"); err != nil {
		session.Cancel()
		_, _ = session.Wait()
		_ = observe("exited")
		return Verdict{}, err
	}
	v, err = session.Wait()
	if e := observe("exited"); e != nil {
		return Verdict{}, e
	}
	return v, err
}
