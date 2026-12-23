package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"time"
	"unicode/utf8"
)

// Engine executes one trusted policy at a time. Fields are configured before
// sharing an Engine across goroutines. Tools must honor context cancellation.
type Engine struct {
	Registry *Registry
	Provider Provider
	Gate     Gate
	// Fallback only applies to a transient provider failure. A malformed reply
	// or an unauthorized tool always stops the task.
	Fallback bool
	Timeout  time.Duration
	// PromptBytes bounds the serialized business prompt, excluding provider framing.
	PromptBytes int
}

func (e Engine) authorize(ctx context.Context, q Query) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Gate != nil {
		return e.Gate(ctx, q)
	}
	return nil
}

// invoke confines ordinary panics to a synchronous planner or reader call.
// Never log the recovered value: adapter exceptions may contain raw responses
// or credentials. This does not isolate goroutines or untrusted native code.
// Policy, authorization, database and stream bugs are deliberately not caught.
func invoke[T any](call func() (T, error)) (value T, err error) {
	defer func() {
		if recover() != nil {
			err = ErrAdapterPanic
		}
	}()
	return call()
}

// choose makes the safe path independent of the model. The provider may see
// only allowed names and bounded, structured history. Its reply
// is a proposal and cannot change the workflow or grant authority.
func (e Engine) choose(ctx context.Context, t Task, d Decision) (Choice, string, int, error) {
	first := Choice{Tool: d.Options[0]}
	if len(d.Options) == 1 {
		return first, "forced", 0, nil
	}
	if e.Provider == nil {
		return first, "rule", 0, nil
	}
	p, size, err := buildPrompt(t, d, e.PromptBytes)
	if err != nil {
		return Choice{}, "", 0, err
	}
	// Keep even a custom embedder's prompt within the receipt size range
	// accepted by the durable replay meter.
	if size > 1<<20 {
		return Choice{}, "", 0, ErrLimit
	}
	c, err := invoke(func() (Choice, error) { return e.Provider.Choose(ctx, p) })
	if ctx.Err() != nil {
		return Choice{}, "", size, ctx.Err()
	}
	if err != nil {
		if !e.Fallback || !errors.Is(err, ErrUnavailable) {
			c.Tool = ""
			return c, "", size, err
		}
		// Keep billed usage from a failed route, but ignore its proposed action.
		c.Tool = first.Tool
		return c, "fallback", size, nil
	}
	if !slices.Contains(d.Options, c.Tool) {
		c.Tool = ""
		return c, "", size, ErrProvider
	}
	return c, "model", size, nil
}

// validUsage rejects corrupt metering before a provider can make an otherwise
// readable journal fail replay. Each route reports at most 2^24 tokens per
// direction at a maximum of 10^9 nano-USD/token. Unknown usage stays unknown.
func (c Choice) validUsage() bool {
	const maxTokens = 1 << 24
	if c.Attempts < 0 || c.Attempts > 2 || len(c.Calls) > c.Attempts ||
		c.InputTokens < 0 || c.InputTokens > 2*maxTokens || c.OutputTokens < 0 || c.OutputTokens > 2*maxTokens ||
		len(c.Model) > 128 || !utf8.ValidString(c.Model) {
		return false
	}
	if c.RequestBytes < 0 || c.RequestBytes > int64(c.Attempts)<<20 {
		return false
	}
	var input, output, totalBytes int64
	for _, call := range c.Calls {
		if call.RequestBytes < 0 || call.RequestBytes > 1<<20 || call.Millis < 0 || len(call.Model) > 128 || !utf8.ValidString(call.Model) ||
			call.Code != "" && !ValidName(call.Code) ||
			call.InputTokens < 0 || call.InputTokens > maxTokens || call.OutputTokens < 0 || call.OutputTokens > maxTokens ||
			call.Estimated != nil && (*call.Estimated < 0 || *call.Estimated > (call.InputTokens+call.OutputTokens)*1e9) {
			return false
		}
		totalBytes += call.RequestBytes
		input += call.InputTokens
		output += call.OutputTokens
	}
	if len(c.Calls) == c.Attempts {
		return totalBytes == c.RequestBytes && input == c.InputTokens && output == c.OutputTokens
	}
	return totalBytes <= c.RequestBytes && input <= c.InputTokens && output <= c.OutputTokens
}

// Advance accepts only a legal, unfinished prefix. An error returns no
// transition, including if the stream consumer failed after a read. Therefore
// this boundary is only suitable for read-only or independently idempotent tools.
func (e Engine) Advance(ctx context.Context, t Task, emit Emit) (Transition, error) {
	if e.Registry == nil {
		return Transition{}, ErrPolicy
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d, err := e.Registry.Replay(t)
	if err != nil {
		return Transition{}, err
	}
	if !e.Registry.Current(t) {
		return Transition{}, ErrChanged
	}
	if d.Status != Ready {
		return Transition{}, ErrPolicy
	}

	step := len(t.Steps) + 1
	send := func(v Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if emit == nil {
			return nil
		}
		v.Step = step
		v.Role = d.Role
		return emit(ctx, v)
	}
	if err = e.authorize(ctx, query(t, d, "")); err != nil {
		return Transition{}, err
	}
	delegated, action, from := e.delegate(t, d)
	if err = send(Event{Kind: "step.started", From: from}); err != nil {
		return Transition{}, err
	}
	start := time.Now()
	e.Provider = e.planner(t, d)
	c, by, promptBytes, planErr := e.choose(ctx, delegated, action)
	if errors.Is(planErr, ErrAdapterPanic) {
		// We have no plan receipt. Keep the durable reservation unsettled
		// so cost reconciliation can see the interrupted external call.
		return Transition{}, planErr
	}
	if !c.validUsage() {
		return Transition{}, ErrProvider
	}
	plan := Event{Kind: "plan.completed", Calls: c.Calls, By: by, Tool: c.Tool, Model: c.Model,
		PromptBytes: promptBytes, RequestBytes: c.RequestBytes, InputTokens: c.InputTokens, OutputTokens: c.OutputTokens,
		Attempts: c.Attempts, Millis: time.Since(start).Milliseconds()}
	if planErr != nil {
		plan.Kind = "plan.failed"
		plan.Code = Code(planErr)
		plan.Tool = ""
	}
	if err = send(plan); err != nil {
		return Transition{}, err
	}
	if planErr != nil {
		return Transition{}, planErr
	}
	q := query(t, d, c.Tool)
	if err = send(Event{Kind: "tool.started", Tool: c.Tool}); err != nil {
		return Transition{}, err
	}
	if err = e.authorize(ctx, q); err != nil {
		return Transition{}, err
	}
	start = time.Now()
	fact, readErr := invoke(func() (Fact, error) { return e.Registry.tools[c.Tool].Read(ctx, q) })
	ms := time.Since(start).Milliseconds()
	// Replay validates the receipt against all legal actions. Also bind it
	// to the actual invocation: another allowed source is still the wrong one.
	if readErr == nil && fact.Tool != q.Tool {
		readErr = ErrEvidence
	}
	if err = e.authorize(ctx, q); err != nil {
		return Transition{}, err
	}
	if err = send(Event{Kind: "tool.finished", Tool: c.Tool, Millis: ms, Code: Code(readErr)}); err != nil {
		return Transition{}, err
	}
	if readErr != nil {
		return Transition{}, readErr
	}

	// Never overwrite the caller's checkpoint, even if its slice has capacity.
	fact.Values = maps.Clone(fact.Values)
	t.Steps = append(slices.Clip(t.Steps), Step{Fact: fact, By: by, Role: d.Role, Millis: ms})
	next, err := e.Registry.Replay(t)
	if err != nil {
		return Transition{}, err
	}
	proof, err := t.Steps[step-1].Checksum()
	if err != nil {
		return Transition{}, ErrEvidence
	}
	if err = send(Event{Kind: "step.verified", Tool: c.Tool, Proof: proof}); err != nil {
		return Transition{}, err
	}
	if err = ctx.Err(); err != nil {
		return Transition{}, err
	}
	return Transition{Task: t, Next: next}, nil
}

// Checksum links the validated fact to its own trace event. The encoding
// orders map keys so the same receipt can be checked after a restart.
func (s Step) Checksum() (string, error) {
	b, err := json.Marshal(s, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:]), nil
}

// Run drives a local, synchronous loop. It returns the last verified
// checkpoint on error. A persistent host should call Advance once per lease.
func (e Engine) Run(ctx context.Context, t Task, emit Emit) (Transition, error) {
	if e.Registry == nil {
		return Transition{}, ErrPolicy
	}
	d, err := e.Registry.Replay(t)
	if err != nil {
		return Transition{}, err
	}
	last := Transition{Task: t, Next: d}
	for last.Next.Status == Ready {
		next, err := e.Advance(ctx, last.Task, emit)
		if err != nil {
			return last, err
		}
		last = next
	}
	return last, nil
}
