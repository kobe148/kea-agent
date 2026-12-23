package control

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/executor"
)

// One delegation per run. Even if a worker dies between process launch and
// its next durable event we never issue a second external request on retry.
const processSchema = `
CREATE TABLE IF NOT EXISTS processes(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id), attempt INTEGER NOT NULL,
 provider TEXT NOT NULL, state TEXT NOT NULL, workspace TEXT NOT NULL,
 updated_ms INTEGER NOT NULL
);
`

// Process describes the last observed OS lifecycle, independent of the
// business decision. An inactive lease says nothing about OS process exit.
type Process struct {
	Provider  string `json:"provider"`
	State     string `json:"state"`
	Workspace string `json:"workspace"`
	Updated   int64  `json:"updated_ms"`
}

func delegated(t agent.Task) bool { return t.Input.Skill == executor.Skill }

func (s *Service) loadProcess(ctx context.Context, tx *sql.Tx, r *Run) error {
	if !delegated(r.Task) {
		return nil
	}
	kind := executor.Kind(r.Task.Snapshot)
	if kind == "" || r.Attempts > 1 {
		return ErrCorrupt
	}
	r.Process = &Process{Provider: kind, State: "not_started", Workspace: "none"}
	if r.Attempts == 0 {
		return nil
	}
	var p Process
	err := tx.QueryRowContext(ctx, `SELECT provider,state,workspace,updated_ms FROM processes WHERE run_id=? AND attempt=?`,
		r.Task.ID, r.Attempts).Scan(&p.Provider, &p.State, &p.Workspace, &p.Updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCorrupt
	}
	if err != nil {
		return err
	}
	if p.Provider != kind || len(r.Task.Steps) > 0 && (p.State != "exited" || p.Workspace != "released") {
		return ErrCorrupt
	}
	if r.leaseUntil <= s.now().UnixMilli() && p.State != "exited" && p.State != "not_started" {
		p.State = "unknown"
	}
	r.Process = &p
	return nil
}

// observe records observations against the original dispatch. Starting a
// process requires a live lease and all current grants. Exit and cleanup can
// still be observed after cancellation. They never write a task checkpoint.
func (s *Service) observe(ctx context.Context, r Run, event string) error {
	return s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if event == "allocating" || event == "launching" || event == "running" {
			if err := s.live(ctx, tx, r); err != nil {
				return err
			}
			if !r.permitted(d) {
				return agent.ErrDenied
			}
		}
		var state, dir string
		err := tx.QueryRowContext(ctx, "SELECT state,workspace FROM processes WHERE run_id=? AND attempt=?",
			r.Task.ID, r.Attempts).Scan(&state, &dir)
		if err != nil {
			return err
		}
		switch {
		case event == "allocating" && state == "reserved" && dir == "none":
			dir = "allocating"
		case event == "allocation_failed" && state == "reserved" && dir == "allocating":
			state, dir = "not_started", "allocation_failed"
		case event == "launching" && state == "reserved" && dir == "allocating":
			state, dir = "launching", "allocated"
		case event == "not_started" && (state == "launching" || state == "reserved" && dir == "allocating"):
			state, dir = "not_started", "allocated"
		case event == "running" && state == "launching":
			state = "running"
		case event == "exited" && (state == "running" || state == "launching"):
			state = "exited"
		case (event == "released" || event == "cleanup_failed") && dir == "allocated" && (state == "exited" || state == "not_started"):
			dir = event
		default:
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE processes SET state=?,workspace=?,updated_ms=? WHERE run_id=? AND attempt=?`,
			state, dir, s.now().UnixMilli(), r.Task.ID, r.Attempts)
		return err
	})
}

// watchProcess also observes cancellation by a different service handle or
// CLI process. It does not hold a DB connection while waiting for the agent.
func (s *Service) watchProcess(ctx context.Context, r Run, cancel context.CancelFunc) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.progress(ctx, r, nil); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}
