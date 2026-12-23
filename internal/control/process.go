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
CREATE INDEX IF NOT EXISTS processes_busy ON processes(state,run_id)
 WHERE state IN ('reserved','launching','running');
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
	var p Process
	err := tx.QueryRowContext(ctx, `SELECT provider,state,workspace,updated_ms FROM processes WHERE run_id=? AND attempt=?`,
		r.Task.ID, r.Attempts).Scan(&p.Provider, &p.State, &p.Workspace, &p.Updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCorrupt
	}
	if err != nil {
		return err
	}
	if r.Attempts == 0 && (p.State != "not_started" || p.Workspace != "none") {
		return ErrCorrupt
	}
	if p.Provider != kind || len(r.Task.Steps) > 0 && (p.State != "exited" || p.Workspace != "released") {
		return ErrCorrupt
	}
	if r.leaseUntil <= s.now().UnixMilli() && p.State != "exited" && p.State != "not_started" && p.State != "operator_confirmed" {
		p.State = "unknown"
	}
	r.Process = &p
	return nil
}

// queueProcess reserves no capacity yet. The pending marker lets the
// scheduler skip busy external lanes without blocking ordinary Go tasks.
func (s *Service) queueProcess(ctx context.Context, tx *sql.Tx, r *Run) error {
	if !delegated(r.Task) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO processes(run_id,attempt,provider,state,workspace,updated_ms)
      VALUES(?,0,?,'not_started','none',?)`, r.Task.ID, executor.Kind(r.Task.Snapshot), r.Created)
	if err != nil {
		return err
	}
	return s.loadProcess(ctx, tx, r)
}

// ConfirmExit is restricted to a local operator with filesystem access. It
// records an independent observation of a lost process. No result, proof,
// ticket or workspace is modified and no work is retried by this command.
func (s *Service) ConfirmExit(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx, _ directory) error {
		r, err := s.load(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.Process == nil || r.Process.State != "unknown" || (r.Next.Status != agent.Cancelled && r.Next.Status != agent.Review) {
			return ErrConflict
		}
		if _, err := readTrace(ctx, tx, r); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE processes SET state='operator_confirmed',workspace='manual_check',updated_ms=?
           WHERE run_id=? AND attempt=?`, s.now().UnixMilli(), id, r.Attempts)
		return err
	})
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

// releaseUnused runs only after this worker has left Advance. If it never
// even requested a workspace, there could not have been an external launch.
// Never infer this after a crash. A dead worker cannot make this assertion.
func (s *Service) releaseUnused(ctx context.Context, r Run) error {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return s.inTx(bounded, func(tx *sql.Tx, _ directory) error {
		_, err := tx.ExecContext(bounded, `UPDATE processes SET state='not_started',updated_ms=?
            WHERE run_id=? AND attempt=? AND state='reserved' AND workspace='none'`, s.now().UnixMilli(), r.Task.ID, r.Attempts)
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
