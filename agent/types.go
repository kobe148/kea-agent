// Package agent implements a bounded, single-step runtime. It does not own a
// database, a network connection or a goroutine. Hosts decide when a task can
// advance, which makes the same loop usable in a CLI and a durable worker.
package agent

import (
	"context"
	"errors"
	"time"
)

// Owner is derived from authentication, never from a model or request body.
type Owner struct {
	Tenant string `json:"tenant"`
	Actor  string `json:"actor"`
}

// Input is an immutable business request during execution. Reported is an
// integer in the skill's smallest unit. A missing value is distinct from zero.
type Input struct {
	Skill       string `json:"skill"`
	Ref         string `json:"ref"`
	Window      string `json:"window,omitempty"`
	Reported    *int64 `json:"reported,omitzero"`
	Question    string `json:"question,omitempty"`
	Thread      string `json:"thread,omitempty"`
	ReuseWindow bool   `json:"reuse_window,omitzero"`
}

// Task contains only the checkpoint needed to replay the domain decisions.
// Attempt counters and lease ownership belong to the storage layer.
type Task struct {
	DataMode     string `json:"data_mode,omitempty"`
	ID           string `json:"id"`
	Owner        Owner  `json:"owner"`
	Input        Input  `json:"input"`
	Edition      string `json:"edition"`
	Snapshot     string `json:"snapshot,omitempty"`
	Steps        []Step `json:"steps"`
	WindowSource string `json:"window_source,omitempty"`
	Memory       []Turn `json:"memory,omitempty"`
}

// Query is bound by the host. A tool never accepts a model-supplied tenant,
// network address or shell command.
type Query struct {
	// Snapshot is the host-bound revision captured at Start. A verifier can
	// use it to check a receipt against that revision after a restart,
	// without confusing a changed export with the original observation.
	Snapshot string
	RunID    string
	Owner    Owner
	Input    Input
	Tool     string
	Role     string
}

// Fact is a small normalized receipt, not an arbitrary upstream response.
// The adapter must preserve upstream identifiers so that mismatches are visible.
type Fact struct {
	Tenant string            `json:"tenant"`
	Ref    string            `json:"ref"`
	Window string            `json:"window,omitempty"`
	Tool   string            `json:"tool"`
	Source string            `json:"source"`
	Values map[string]string `json:"values"`
}

// Step records exactly one validated read and the path that chose it.
type Step struct {
	Fact   Fact   `json:"fact"`
	By     string `json:"by"`
	Role   string `json:"role"`
	Millis int64  `json:"elapsed_ms"`
}

type Status string

const (
	Ready     Status = "ready"
	Waiting   Status = "waiting"
	Review    Status = "review"
	Done      Status = "done"
	Cancelled Status = "cancelled"
	Approval  Status = "approval"
)

// Decision belongs to a deterministic workflow. Only Ready permits another
// read. Options are an ordered allowlist, with the safest default first.
type Decision struct {
	Status  Status   `json:"status"`
	Reason  string   `json:"reason,omitempty"`
	Answer  string   `json:"answer,omitempty"`
	Role    string   `json:"role,omitempty"`
	Options []string `json:"options,omitempty"`
	Hint    string   `json:"hint,omitempty"`
}

// Skill is versioned because replaying a checkpoint under a different decision
// rule may change its meaning. Decide and Validate must be pure and deterministic.
type Skill struct {
	// DataMode labels the origin for operators without exposing its endpoint.
	DataMode string
	// Snapshot reads only an immutable local revision index. Never perform I/O here.
	Snapshot      func(Owner, Input) string
	Agents        map[string]Specialist
	Name, Edition string
	Tools         []string
	Validate      func(Input) error
	Decide        func(Input, []Step) Decision
}

// Tool separates reading from receipt validation. Replay calls Validate only.
type Tool struct {
	Name, Description string
	Read              func(context.Context, Query) (Fact, error)
	Validate          func(Query, Fact) error
}

// Prompt is deliberately narrower than Task. No access token, raw evidence,
// user ID or resource identifier goes to the planner.
type Prompt struct {
	Skill   string         `json:"skill"`
	Role    string         `json:"role"`
	Allowed []string       `json:"allowed"`
	Hint    string         `json:"hint,omitempty"`
	History []string       `json:"history"`
	Recent  []Turn         `json:"recent,omitempty"`
	Earlier map[string]int `json:"earlier,omitempty"`
}

// ModelCall records one route attempt. A missing cost means usage or a rate
// was not available. The unit is one billionth of a US dollar.
type ModelCall struct {
	// RequestBytes counts the serialized body of this attempt when supplied
	// by a transport. Retries have distinct envelopes and possibly models.
	RequestBytes int64  `json:"request_bytes,omitzero"`
	Model        string `json:"model"`
	Code         string `json:"code,omitempty"`
	Millis       int64  `json:"elapsed_ms"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Estimated    *int64 `json:"estimated_nano_usd,omitzero"`
}

// Choice can name one tool only. Reported usage may be unknown on errors.
type Choice struct {
	RequestBytes              int64
	Tool                      string
	Model                     string
	InputTokens, OutputTokens int64
	Attempts                  int
	Calls                     []ModelCall
}

type Provider interface {
	Choose(context.Context, Prompt) (Choice, error)
}

// ProviderFunc lets tests and embedders supply a planner without a wrapper type.
type ProviderFunc func(context.Context, Prompt) (Choice, error)

func (f ProviderFunc) Choose(ctx context.Context, p Prompt) (Choice, error) { return f(ctx, p) }

// Event carries trace metadata only. Persisted events must never include
// provider error bodies, private prompts, credentials or unfiltered results.
type Event struct {
	// One logical business prompt per plan. RequestBytes sums the serialized
	// provider bodies, including retries. Both are distinct from billed tokens.
	PromptBytes  int         `json:"prompt_bytes,omitzero"`
	RequestBytes int64       `json:"request_bytes,omitzero"`
	Proof        string      `json:"receipt_checksum,omitempty"`
	From         string      `json:"from_role,omitempty"`
	Calls        []ModelCall `json:"model_calls,omitempty"`
	Units        int64       `json:"reserved_units,omitzero"`
	Kind         string      `json:"kind"`
	Step         int         `json:"step,omitzero"`
	Role         string      `json:"role,omitempty"`
	Tool         string      `json:"tool,omitempty"`
	By           string      `json:"by,omitempty"`
	Code         string      `json:"code,omitempty"`
	Millis       int64       `json:"elapsed_ms,omitzero"`
	Model        string      `json:"model,omitempty"`
	InputTokens  int64       `json:"input_tokens,omitzero"`
	OutputTokens int64       `json:"output_tokens,omitzero"`
	Attempts     int         `json:"attempts,omitzero"`
}

// Emit is a cancellable, ordered sink. Returning an error prevents the next
// action. A durable host must fence this callback with its lease as well.
type Emit func(context.Context, Event) error

// Gate runs before planning, immediately before a read and after it returns.
type Gate func(context.Context, Query) error

// Transition never contains more than one new fact. The caller commits the
// checkpoint and decision together or discards both if its lease expired.
type Transition struct {
	Task Task
	Next Decision
}

const MaxSteps = 12
const defaultTimeout = 5 * time.Second

var (
	ErrInput        = errors.New("invalid input")
	ErrEvidence     = errors.New("invalid evidence")
	ErrChanged      = errors.New("source revision changed")
	ErrPolicy       = errors.New("invalid policy")
	ErrDenied       = errors.New("access denied")
	ErrAdapterPanic = errors.New("adapter panicked")
	ErrProvider     = errors.New("invalid provider response")
	ErrUnavailable  = errors.New("tool unavailable")
	ErrLimit        = errors.New("limit reached")
)

// Code deliberately maps errors to a closed vocabulary for traces and HTTP.
func Code(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrInput):
		return "invalid_input"
	case errors.Is(err, ErrDenied):
		return "access_denied"
	case errors.Is(err, ErrEvidence):
		return "invalid_evidence"
	case errors.Is(err, ErrChanged):
		return "source_changed"
	case errors.Is(err, ErrPolicy):
		return "invalid_policy"
	case errors.Is(err, ErrAdapterPanic):
		return "adapter_panic"
	case errors.Is(err, ErrProvider):
		return "provider_error"
	case errors.Is(err, ErrLimit):
		return "limit_reached"
	default:
		return "unavailable"
	}
}
