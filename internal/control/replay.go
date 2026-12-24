package control

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/kobe148/kea-agent/agent"
)

// Meter separates observed token counts from the priced subset. Unknown
// charges must not be silently included in a zero-cost success statistic.
type Meter struct {
	PromptBytes  int64 `json:"prompt_bytes,omitzero"`
	RequestBytes int64 `json:"request_bytes,omitzero"`
	// Delegations are reserved external attempts. No provider bill was observed.
	Delegations int `json:"unpriced_delegations,omitzero"`
	// Unsettled counts precharged plans for which no model outcome was observed.
	// The process might have died before or after the external request.
	Unsettled int   `json:"unsettled_plans"`
	Attempts  int   `json:"model_attempts"`
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	Estimate  int64 `json:"estimated_nano_usd"`
	Unpriced  int   `json:"unpriced_attempts"`
	Fallbacks int   `json:"rule_fallbacks"`
}

func (m *Meter) add(ev agent.Event) error {
	if ev.Attempts < 0 || ev.Attempts > 2 || len(ev.Calls) > ev.Attempts || ev.InputTokens < 0 || ev.OutputTokens < 0 {
		return ErrCorrupt
	}
	if ev.PromptBytes < 0 || ev.PromptBytes > 1<<20 || ev.RequestBytes < 0 || ev.RequestBytes > int64(ev.Attempts)<<20 {
		return ErrCorrupt
	}
	m.PromptBytes += int64(ev.PromptBytes)
	m.RequestBytes += ev.RequestBytes
	m.Attempts += ev.Attempts
	m.Input += ev.InputTokens
	m.Output += ev.OutputTokens
	m.Unpriced += ev.Attempts - len(ev.Calls)
	if ev.By == "fallback" {
		m.Fallbacks++
	}
	for _, c := range ev.Calls {
		if c.Estimated == nil {
			m.Unpriced++
			continue
		}
		if *c.Estimated < 0 || *c.Estimated > 1<<62-1-m.Estimate {
			return ErrCorrupt
		}
		m.Estimate += *c.Estimated
	}
	return nil
}

// Span is one lease attempt, including incomplete attempts followed by a
// retry. TraceID is the task ID and the span ID is unique within that task.
type Span struct {
	Units  int64         `json:"reserved_units"`
	ID     int64         `json:"span_id"`
	Step   int           `json:"step"`
	Start  int64         `json:"started_ms"`
	End    int64         `json:"ended_ms,omitzero"`
	State  string        `json:"state"`
	Events []agent.Event `json:"events"`
}

type Trace struct {
	TraceID  string         `json:"trace_id"`
	Version  int64          `json:"version"`
	Decision agent.Decision `json:"decision"`
	Spans    []Span         `json:"spans"`
	Meter    Meter          `json:"usage"`
	Entries  int64          `json:"event_count"`
	Checksum string         `json:"event_checksum"`
}

// chain binds the exact stored event bytes and metadata to their prefix.
// This detects accidents and partial restores, not an administrator with
// write access to both the events and their checksum.
func chain(head, id string, r Record, raw []byte) string {
	return digest(fmt.Appendf(nil, "%s/%s/%d/%d/%d/%d/%s", head, id, r.Seq, r.At, r.Attempt, r.Version, raw))
}

// Replay is strictly offline. Verify the task and event history in a single
// authorized snapshot. No provider, reader, ticket or sandbox is invoked.
func (s *Service) Replay(ctx context.Context, p Principal, id string) (Trace, error) {
	var trace Trace
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.owned(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		trace, err = readTrace(ctx, tx, r)
		return err
	})
	if err != nil {
		return Trace{}, err
	}
	return trace, nil
}

func readTrace(ctx context.Context, tx *sql.Tx, r Run) (Trace, error) {
	tr := Trace{TraceID: r.Task.ID, Version: r.Version, Decision: r.Next}
	var count int64
	var head string
	err := tx.QueryRowContext(ctx, "SELECT seq,checksum FROM trace_heads WHERE run_id=?", tr.TraceID).Scan(&count, &head)
	if errors.Is(err, sql.ErrNoRows) {
		return Trace{}, ErrCorrupt
	}
	if err != nil {
		return Trace{}, err
	}
	if count < 1 || count > 256 {
		return Trace{}, ErrCorrupt
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,at_ms,attempt,version,event FROM events WHERE run_id=? ORDER BY seq`, tr.TraceID)
	if err != nil {
		return Trace{}, err
	}
	defer rows.Close()
	var version, reserved int64
	var lastReason, tabProof string
	var current *Span
	committed := 0
	for rows.Next() {
		var rec Record
		var raw []byte
		if err := rows.Scan(&rec.Seq, &rec.At, &rec.Attempt, &rec.Version, &raw); err != nil {
			return Trace{}, err
		}
		if rec.Seq != tr.Entries+1 || rec.Seq > count || json.Unmarshal(raw, &rec.Event, json.RejectUnknownMembers(true)) != nil {
			return Trace{}, ErrCorrupt
		}
		tr.Entries = rec.Seq
		tr.Checksum = chain(tr.Checksum, tr.TraceID, rec, raw)
		ev := rec.Event
		switch ev.Kind {
		case "run.created":
			if rec.Seq != 1 {
				return Trace{}, ErrCorrupt
			}
			version = 1
			lastReason = ev.Code
		case "browser.received", "run.amended", "run.released", "run.halted", "run.cancelled", "approval.decided":
			if ev.Kind == "browser.received" {
				if !r.isTab() || tabProof != "" || ev.Proof == "" || current != nil {
					return Trace{}, ErrCorrupt
				}
				tabProof = ev.Proof
			}
			if ev.Kind == "approval.decided" {
				b, err := encode(r.Action)
				if r.Action == nil || err != nil || ev.Proof != "" && ev.Proof != digest(b) {
					return Trace{}, ErrCorrupt
				}
			}
			version++
			lastReason = ev.Code
			if current != nil {
				current.State = ev.Kind
				current.End = rec.At
				current = nil
			}
		case "step.claimed":
			if rec.Attempt != int64(len(tr.Spans)+1) || ev.Step != committed+1 || ev.Units < 0 {
				return Trace{}, ErrCorrupt
			}
			if current != nil {
				current.State = "superseded"
			}
			tr.Spans = append(tr.Spans, Span{Units: ev.Units, ID: rec.Attempt, Step: ev.Step, Start: rec.At, State: "incomplete"})
			current = &tr.Spans[len(tr.Spans)-1]
			reserved += ev.Units
		case "step.committed":
			if current == nil || committed >= len(r.Task.Steps) || !matches(*current, r.Task.Steps[committed]) {
				return Trace{}, ErrCorrupt
			}
			committed++
			version++
			lastReason = ev.Code
			current.State = "committed"
			current.End = rec.At
			current = nil
		case "step.started", "plan.completed", "plan.failed", "tool.started", "tool.finished", "step.verified":
			if current == nil || rec.Attempt != current.ID || ev.Step != current.Step {
				return Trace{}, ErrCorrupt
			}
			current.Events = append(current.Events, ev)
			if err := tr.Meter.add(ev); err != nil {
				return Trace{}, err
			}
		default:
			// Only known event names may reach replay or an SSE event field,
			// including interrupted steps that never produced a receipt.
			return Trace{}, ErrCorrupt
		}
		if rec.Version != version || rec.Attempt != int64(len(tr.Spans)) {
			return Trace{}, ErrCorrupt
		}
	}
	if err := rows.Err(); err != nil {
		return Trace{}, err
	}
	// The stop reason lives outside the checkpoint blob. Bind it to the
	// most recent state transition even when two reasons map to review.
	if tabProof != r.tabProof || lastReason != r.Next.Reason || tr.Checksum != head || tr.Entries != count || version != r.Version || int64(len(tr.Spans)) != r.Attempts ||
		reserved != r.Units || committed != len(r.Task.Steps) {
		return Trace{}, ErrCorrupt
	}
	for _, span := range tr.Spans {
		if delegated(r.Task) {
			tr.Meter.Delegations++
			continue
		}
		if span.Units > 1 && !slices.ContainsFunc(span.Events, func(ev agent.Event) bool { return ev.Kind == "plan.completed" || ev.Kind == "plan.failed" }) {
			tr.Meter.Unsettled++
		}
	}
	return tr, nil
}

// matches correlates a committed fact with the exact successful read. A
// tool.finished event alone is never evidence of a valid checkpoint.
func matches(span Span, step agent.Step) bool {
	order := []string{"step.started", "plan.completed", "tool.started", "tool.finished", "step.verified"}
	if len(span.Events) != len(order) {
		return false
	}
	for i, ev := range span.Events {
		if ev.Kind != order[i] || ev.Role != step.Role || ev.Code != "" || i > 0 && ev.Tool != step.Fact.Tool {
			return false
		}
	}
	// Older offline journals predate receipt checksums. New commits require one.
	if proof := span.Events[4].Proof; proof != "" {
		checksum, err := step.Checksum()
		if err != nil || proof != checksum {
			return false
		}
	}
	return span.Events[1].By == step.By && span.Events[3].Millis == step.Millis
}

// Metrics describes at most the current actor's latest 50 submissions. Only
// currently readable runs contribute. Always expose the terminal denominator.
type Metrics struct {
	Sample   int                  `json:"sample"`
	Terminal int                  `json:"terminal"`
	Statuses map[agent.Status]int `json:"statuses"`
	Reasons  map[string]int       `json:"reasons"`
	P95      int64                `json:"terminal_p95_ms"`
	Units    int64                `json:"reserved_units"`
	Meter    Meter                `json:"usage"`
}

func (s *Service) Metrics(ctx context.Context, p Principal) (Metrics, error) {
	m := Metrics{Statuses: make(map[agent.Status]int), Reasons: make(map[string]int)}
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.current(p) {
			return agent.ErrDenied
		}
		rows, err := tx.QueryContext(ctx, "SELECT id FROM runs WHERE tenant=? AND actor=? ORDER BY rowid DESC LIMIT 50", p.owner.Tenant, p.owner.Actor)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return errors.Join(err, rows.Close())
			}
			ids = append(ids, id)
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		var durations []int64
		for _, id := range ids {
			r, err := s.owned(ctx, tx, d, p, id)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			tr, err := readTrace(ctx, tx, r)
			if err != nil {
				return err
			}
			m.Sample++
			m.Statuses[r.Next.Status]++
			if r.Next.Reason != "" {
				m.Reasons[r.Next.Reason]++
			}
			m.Units += r.Units
			m.Meter.Unsettled += tr.Meter.Unsettled
			m.Meter.Delegations += tr.Meter.Delegations
			for _, span := range tr.Spans {
				for _, ev := range span.Events {
					if err := m.Meter.add(ev); err != nil {
						return err
					}
				}
			}
			switch r.Next.Status {
			case agent.Done, agent.Review, agent.Cancelled:
				m.Terminal++
				durations = append(durations, max(0, r.Updated-r.Created))
			}
		}
		slices.Sort(durations)
		if n := len(durations); n > 0 {
			m.P95 = durations[(95*n+99)/100-1]
		}
		return nil
	})
	if err != nil {
		return Metrics{}, err
	}
	return m, nil
}
