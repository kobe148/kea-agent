package control

import (
	"context"
	"database/sql"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

// A Message is a typed handoff projected from a verified predecessor trace.
// No free text, business values or model instructions cross the edge. A retry
// reads the same immutable receipt rather than consuming a destructive queue.
type Message struct {
	From     string       `json:"from"`
	Status   agent.Status `json:"status"`
	Reason   string       `json:"reason"`
	Checksum string       `json:"event_checksum"`
}

type Node struct {
	Browser  *TabStatus   `json:"browser,omitzero"`
	Process  *Process     `json:"process,omitzero"`
	Name     string       `json:"name"`
	Needs    []string     `json:"needs"`
	Inbox    []Message    `json:"inbox"`
	RunID    string       `json:"run_id"`
	Version  int64        `json:"version"`
	Skill    string       `json:"skill"`
	Ref      string       `json:"ref"`
	Mode     string       `json:"data_mode"`
	Status   agent.Status `json:"status"`
	Reason   string       `json:"reason,omitempty"`
	Answer   string       `json:"answer,omitempty"`
	Changed  bool         `json:"source_changed,omitzero"`
	Attempts int64        `json:"attempts"`
	InFlight bool         `json:"in_flight"`
	Steps    int          `json:"steps"`
	Units    int64        `json:"reserved_units"`
	Meter    Meter        `json:"usage"`
	Checksum string       `json:"event_checksum"`
	Updated  int64        `json:"updated_ms"`
}

type Workflow struct {
	Origin   *Origin `json:"origin,omitzero"`
	ID       string  `json:"id"`
	Revision int64   `json:"revision"`
	Status   string  `json:"status"`
	Created  int64   `json:"created_ms"`
	Deadline int64   `json:"deadline_ms"`
	InFlight int     `json:"in_flight"`
	Units    int64   `json:"reserved_units"`
	Tasks    []Node  `json:"tasks"`
}

func (w Workflow) terminal() bool {
	return w.Status == "done" || w.Status == "review" || w.Status == "cancelled"
}

// GetWorkflow returns a single consistent snapshot. Even a caller who knows
// the workflow ID cannot use one surviving grant to read revoked siblings.
func (s *Service) GetWorkflow(ctx context.Context, p Principal, id string) (Workflow, error) {
	var w Workflow
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		var err error
		w, err = s.workflow(ctx, tx, d, p, id)
		return err
	})
	if err != nil {
		return Workflow{}, err
	}
	return w, nil
}

func (s *Service) workflow(ctx context.Context, tx *sql.Tx, d directory, p Principal, id string) (Workflow, error) {
	if !d.current(p) {
		return Workflow{}, agent.ErrDenied
	}
	return s.workflowForOwner(ctx, tx, d, p.owner, id)
}

// Callers must first validate interactive access or a specific delivery
// grant in this transaction. Always recheck the stored manifest's scope.
func (s *Service) workflowForOwner(ctx context.Context, tx *sql.Tx, d directory, owner agent.Owner, id string) (Workflow, error) {
	m, err := loadManifest(ctx, tx, owner, id)
	if err != nil {
		return Workflow{}, err
	}
	if !m.permits(d) {
		return Workflow{}, ErrNotFound
	}
	w := Workflow{ID: id, Revision: m.revision, Created: m.created, Origin: m.Origin}
	messages := make(map[string]Message)
	states := make(map[string]agent.Status)
	now := s.now().UnixMilli()
	var ready, waiting, failed bool
	for _, b := range m.Tasks {
		r, tr, err := s.verifiedChild(ctx, tx, m, b)
		if err != nil {
			return Workflow{}, err
		}
		gate := orchestration.Gate(b.Needs, states)
		// Terminal failures may also be caused by explicit cancellation or
		// expiry. A child that performed reads must have passed its gate.
		if r.Next.Status == orchestration.Blocked && gate != orchestration.Blocked ||
			(r.Attempts > 0 || r.Next.Status == agent.Done || r.Next.Status == agent.Ready ||
				r.Next.Status == agent.Waiting || r.Next.Status == agent.Approval) && gate != agent.Ready {
			return Workflow{}, ErrCorrupt
		}
		n := Node{Browser: r.Browser, Process: r.Process, Name: b.Name, Needs: b.Needs, RunID: b.RunID, Version: r.Version, Skill: b.Skill, Ref: b.Ref,
			Mode: r.Task.DataMode, Status: r.Next.Status, Reason: r.Next.Reason, Answer: r.Next.Answer,
			Changed: r.SourceChanged, Attempts: r.Attempts, InFlight: r.leaseUntil > now, Steps: len(r.Task.Steps),
			Units: r.Units, Meter: tr.Meter, Checksum: tr.Checksum, Updated: r.Updated}
		for _, name := range b.Needs {
			if message, ok := messages[name]; ok {
				n.Inbox = append(n.Inbox, message)
			}
		}
		if n.InFlight {
			w.InFlight++
		}
		if w.Deadline == 0 || r.Deadline < w.Deadline {
			w.Deadline = r.Deadline
		}
		w.Units += r.Units
		w.Tasks = append(w.Tasks, n)
		states[n.Name] = n.Status
		if !orchestration.Pending(n.Status) {
			messages[n.Name] = Message{From: n.Name, Status: n.Status, Reason: n.Reason, Checksum: n.Checksum}
		}
		switch n.Status {
		case agent.Ready:
			ready = true
		case agent.Approval, agent.Waiting:
			waiting = true
		case agent.Review, agent.Cancelled:
			failed = true
		}
	}
	// Independent work can keep running even after a branch failed. Never
	// report a terminal workflow while a different branch still needs input.
	switch {
	case m.mode == "cancelled":
		w.Status = "cancelled"
	case m.mode == "paused" && (ready || waiting):
		w.Status = "paused"
	case ready:
		w.Status = "running"
	case waiting:
		w.Status = "waiting"
	case failed:
		w.Status = "review"
	default:
		w.Status = "done"
	}
	return w, nil
}

// CommandWorkflow implements graceful pause and fenced cancellation. A pause
// leaves in-flight reads alone and prevents new leases, amendments and votes.
// Expiry still runs. Cancellation changes all pending child versions atomically.
func (s *Service) CommandWorkflow(ctx context.Context, p Principal, id, command string, revision int64) (Workflow, error) {
	var result Workflow
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		w, err := s.workflow(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		if w.Revision != revision || w.terminal() {
			return ErrConflict
		}
		mode := ""
		switch command {
		case "pause":
			if w.Status == "paused" {
				return ErrConflict
			}
			mode = "paused"
		case "resume":
			if w.Status != "paused" || s.now().UnixMilli() >= w.Deadline {
				return ErrConflict
			}
			mode = "active"
		case "cancel":
			mode = "cancelled"
			for _, n := range w.Tasks {
				if !orchestration.Pending(n.Status) {
					continue
				}
				r, err := s.load(ctx, tx, n.RunID)
				if err != nil {
					return err
				}
				r.halt("cancelled")
				if err = s.persist(ctx, tx, &r, "run.cancelled"); err != nil {
					return err
				}
			}
		default:
			return agent.ErrInput
		}
		_, err = tx.ExecContext(ctx, `UPDATE workflows SET mode=?,revision=revision+1 WHERE id=? AND revision=?`, mode, id, revision)
		if err != nil {
			return err
		}
		result, err = s.workflow(ctx, tx, d, p, id)
		return err
	})
	if err != nil {
		return Workflow{}, err
	}
	return result, nil
}
