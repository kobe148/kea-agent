package control

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/internal/executor"
)

// claim owns exactly one step. BEGIN IMMEDIATE prevents two handles from
// selecting the same free row. The attempt is incremented before any I/O,
// even when the process dies right after committing the lease.
func (s *Service) claim(ctx context.Context) (Run, bool, error) {
	var claimed Run
	var found bool
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		now := s.now()
		id, err := s.candidate(ctx, tx, now.UnixMilli())
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		r, err := s.load(ctx, tx, id)
		if err == nil {
			_, err = readTrace(ctx, tx, r)
		}
		if err == nil && r.Deadline > now.UnixMilli() && r.permitted(d) {
			err = s.checkParents(ctx, tx, r)
		}
		if errors.Is(err, agent.ErrChanged) {
			r.halt("source_changed")
			return s.commit(ctx, tx, &r, "run.halted")
		}
		if errors.Is(err, ErrCorrupt) {
			return quarantine(ctx, tx, id)
		}
		if err != nil {
			return err
		}
		switch {
		case r.Deadline <= now.UnixMilli():
			r.halt("expired")
		case r.isTab() && r.Next.Status == agent.Waiting:
			r.halt("browser_disconnected")
		case !r.permitted(d):
			r.halt("access_denied")
		case delegated(r.Task) && r.Attempts > 0:
			// A restarted process cannot know if the first call already
			// incurred a charge. Require an explicit new job for a retry.
			r.halt("external_outcome_unknown")
		case !s.engine.Registry.Current(r.Task):
			r.halt("source_changed")
		case r.Attempts >= agent.MaxSteps*2:
			r.halt("limit_reached")
		}
		if r.stop != "" {
			return s.commit(ctx, tx, &r, "run.halted")
		}
		units, err := s.reserve(ctx, tx, &r, now)
		if errors.Is(err, agent.ErrLimit) {
			r.halt("budget_exhausted")
			return s.commit(ctx, tx, &r, "run.halted")
		}
		if err != nil {
			return err
		}
		r.Attempts++
		lease := s.lease
		if delegated(r.Task) {
			lease = executor.MaxDuration + 5*time.Second
			_, err = tx.ExecContext(ctx, `UPDATE processes SET attempt=?,state='reserved',updated_ms=? WHERE run_id=? AND attempt=0`, r.Attempts, now.UnixMilli(), id)
			if err != nil {
				return err
			}
		}
		r.leaseUntil = min(r.Deadline, now.Add(lease).UnixMilli())
		_, err = tx.ExecContext(ctx, `UPDATE runs SET attempt=?,lease_ms=? WHERE id=?`, r.Attempts, r.leaseUntil, id)
		if err != nil {
			return err
		}
		claimed = r
		return s.append(ctx, tx, r, agent.Event{Kind: "step.claimed", Units: units, Step: len(r.Task.Steps) + 1})
	})
	if err != nil {
		return Run{}, false, err
	}
	return claimed, found, nil
}

// live fences every progress record as well as the final write. Testing only
// the version would let an expired worker commit after its successor claimed
// the same version. Checking only the lease time misses cancellation.
func (s *Service) live(ctx context.Context, tx *sql.Tx, r Run) error {
	var one int
	now := s.now().UnixMilli()
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE id=? AND tenant=? AND actor=? AND
  version=? AND attempt=? AND lease_ms>? AND deadline_ms>? AND status='ready'`,
		r.Task.ID, r.Task.Owner.Tenant, r.Task.Owner.Actor, r.Version, r.Attempts, now, now).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLease
	}
	return err
}

func (s *Service) progress(ctx context.Context, r Run, ev *agent.Event) error {
	return s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if err := s.live(ctx, tx, r); err != nil {
			return err
		}
		if !r.permitted(d) {
			return agent.ErrDenied
		}
		if ev == nil {
			return nil
		}
		return s.append(ctx, tx, r, *ev)
	})
}

func (s *Service) finish(ctx context.Context, r Run, tr agent.Transition, cause error) error {
	return s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if err := s.live(ctx, tx, r); err != nil {
			return err
		}
		if !r.permitted(d) {
			cause = agent.ErrDenied
		}
		if cause != nil {
			r.halt(agent.Code(cause))
			return s.commit(ctx, tx, &r, "run.halted")
		}
		// Recompute the decision inside the commit boundary. A worker can add
		// one fact only and cannot replace an earlier observation or change scope.
		if len(tr.Task.Steps) != len(r.Task.Steps)+1 {
			return agent.ErrEvidence
		}
		prefix := tr.Task
		prefix.Steps = prefix.Steps[:len(r.Task.Steps)]
		if !reflect.DeepEqual(prefix, r.Task) {
			return agent.ErrEvidence
		}
		trace, err := readTrace(ctx, tx, r)
		if err != nil {
			return err
		}
		if len(trace.Spans) == 0 {
			return agent.ErrEvidence
		}
		current := trace.Spans[len(trace.Spans)-1]
		if current.ID != r.Attempts || current.State != "incomplete" || !matches(current, tr.Task.Steps[len(r.Task.Steps)]) || current.Events[len(current.Events)-1].Proof == "" {
			return agent.ErrEvidence
		}
		next, err := s.engine.Registry.Replay(tr.Task)
		if err != nil {
			return err
		}
		// Replay can cross a deadline. Check again after validation, immediately
		// before updating the checkpoint in the same write transaction.
		if err := s.live(ctx, tx, r); err != nil {
			return err
		}
		r.Task, r.Next = tr.Task, next
		if err := s.loadProcess(ctx, tx, &r); err != nil {
			return err
		}
		return s.commit(ctx, tx, &r, "step.committed")
	})
}

// WorkOne advances a single row or reports an idle queue. A parent shutdown
// leaves the lease to expire. A tool deadline becomes a durable review result.
func (s *Service) WorkOne(ctx context.Context) (bool, error) {
	r, found, err := s.claim(ctx)
	if err != nil || !found || r.Task.ID == "" {
		return found, err
	}
	e := s.engine
	if r.isTab() {
		ctx = browser.WithEvidence(ctx, r.observations)
	}
	prior := e.Gate
	e.Gate = func(ctx context.Context, q agent.Query) error {
		if prior != nil {
			if err := prior(ctx, q); err != nil {
				return err
			}
		}
		return s.progress(ctx, r, nil)
	}
	stepCtx, cancel := context.WithTimeout(ctx, time.Duration(r.leaseUntil-s.now().UnixMilli())*time.Millisecond)
	defer cancel()
	if delegated(r.Task) {
		e.Timeout = executor.MaxDuration
		stepCtx = executor.WithLifecycle(stepCtx, func(c context.Context, state string) error { return s.observe(c, r, state) })
		stop := s.watchProcess(stepCtx, r, cancel)
		defer stop()
	}
	tr, cause := e.Advance(stepCtx, r.Task, func(ctx context.Context, v agent.Event) error {
		return s.progress(ctx, r, &v)
	})
	if delegated(r.Task) && cause != nil {
		if err := s.releaseUnused(ctx, r); err != nil {
			return true, err
		}
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if errors.Is(cause, ErrLease) {
		return true, nil
	}
	err = s.finish(ctx, r, tr, cause)
	if errors.Is(err, ErrLease) {
		return true, nil
	}
	return true, err
}

func quarantine(ctx context.Context, tx *sql.Tx, id string) error {
	// Keep a damaged checkpoint intact for inspection. Never let it starve
	// unrelated tasks by remaining first in the ready queue.
	// Quarantine an inconsistent graph as a unit. Its other leases
	// must also lose the right to commit.
	if _, err := tx.ExecContext(ctx, `UPDATE workflows SET mode='corrupt' WHERE id IN
                (SELECT workflow_id FROM workflow_tasks WHERE run_id=?)`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE runs SET status='corrupt',lease_ms=0 WHERE id=? OR
                (status IN ('ready','waiting','approval','blocked') AND id IN (SELECT run_id FROM workflow_tasks WHERE
                  workflow_id IN (SELECT workflow_id FROM workflow_tasks WHERE run_id=?)))`, id, id)
	return err
}
