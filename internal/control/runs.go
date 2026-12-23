package control

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"

	"github.com/kobe148/kea-agent/agent"
)

// Submit is idempotent per actor and tenant. Fingerprint the request as the
// caller submitted it. Defaults derived later from memory must not affect a retry.
func (s *Service) Submit(ctx context.Context, p Principal, key string, in agent.Input) (Run, bool, error) {
	if !identifier.MatchString(key) {
		return Run{}, false, agent.ErrInput
	}
	body, err := encode(in)
	if err != nil {
		return Run{}, false, agent.ErrInput
	}
	fingerprint := digest(body)
	var r Run
	created := false
	err = s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.current(p) || !d.permits(p.owner, in) {
			return agent.ErrDenied
		}
		var id, previous string
		err := tx.QueryRowContext(ctx, `SELECT id,request_hash FROM runs WHERE tenant=? AND actor=? AND idem=?`,
			p.owner.Tenant, p.owner.Actor, key).Scan(&id, &previous)
		switch {
		case err == nil:
			if previous != fingerprint {
				return ErrConflict
			}
			r, err = s.owned(ctx, tx, d, p, id)
			if err == nil {
				_, err = readTrace(ctx, tx, r)
			}
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if err := s.admit(ctx, tx, p.owner.Tenant); err != nil {
			return err
		}
		task, err := s.prepare(ctx, tx, p.owner, in)
		if err != nil {
			return err
		}
		r, err = s.insertRun(ctx, tx, task, key, fingerprint, false)
		created = err == nil
		return err
	})
	if err != nil {
		return Run{}, false, err
	}
	return r, created, nil
}

// insertRun is shared by standalone and graph admission. A dependent task
// starts with no dispatchable status, even before its first worker exists.
func (s *Service) insertRun(ctx context.Context, tx *sql.Tx, task agent.Task, key, fingerprint string, held bool) (Run, error) {
	next, err := s.engine.Registry.Replay(task)
	if err != nil {
		return Run{}, err
	}
	next = beforeDispatch(task, next)
	if held {
		if next.Status != agent.Ready && next.Status != agent.Waiting {
			return Run{}, agent.ErrInput
		}
		next = heldDecision()
	}
	raw, err := encode(task)
	if err != nil {
		return Run{}, err
	}
	now := s.now()
	r := Run{Task: task, Next: next, Version: 1, Created: now.UnixMilli(), Updated: now.UnixMilli(), Deadline: now.Add(s.lifetime).UnixMilli()}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs(id,tenant,actor,idem,request_hash,task,checksum,status,stop,version,attempt,lease_ms,created_ms,updated_ms,deadline_ms)
   VALUES(?,?,?,?,?,?,?,?,'',1,0,0,?,?,?)`, task.ID, task.Owner.Tenant, task.Owner.Actor, key, fingerprint, raw, digest(raw), next.Status, r.Created, r.Updated, r.Deadline)
	if err != nil {
		return Run{}, err
	}
	if err := s.queueProcess(ctx, tx, &r); err != nil {
		return Run{}, err
	}
	if in := task.Input; in.Thread != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO turns(run_id,tenant,actor,skill,ref,thread) VALUES(?,?,?,?,?,?)`, task.ID, task.Owner.Tenant, task.Owner.Actor, in.Skill, in.Ref, in.Thread)
		if err != nil {
			return Run{}, err
		}
	}
	return r, s.append(ctx, tx, r, agent.Event{Kind: "run.created", Code: next.Reason})
}

func (s *Service) owned(ctx context.Context, tx *sql.Tx, d directory, p Principal, id string) (Run, error) {
	if !d.current(p) {
		return Run{}, agent.ErrDenied
	}
	// Check the owner before decoding the row. Even corrupt checkpoints must
	// not reveal whether another tenant's task exists.
	var ok int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id=? AND tenant=? AND actor=?", id, p.owner.Tenant, p.owner.Actor).Scan(&ok); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, ErrNotFound
		}
		return Run{}, err
	}
	r, err := s.load(ctx, tx, id)
	if err != nil {
		return Run{}, err
	}
	if !r.permitted(d) {
		return Run{}, ErrNotFound
	}
	return r, nil
}

// Get always checks the live directory and replays the exact stored prefix.
func (s *Service) Get(ctx context.Context, p Principal, id string) (Run, error) {
	var r Run
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		var err error
		r, err = s.owned(ctx, tx, d, p, id)
		if err == nil {
			_, err = readTrace(ctx, tx, r)
		}
		return err
	})
	if err != nil {
		return Run{}, err
	}
	return r, nil
}

// Amendment can only fill missing business fields. A correction to an
// already bound object or observation requires a new idempotency key.
type Amendment struct {
	Version  int64  `json:"version"`
	Window   string `json:"window,omitempty"`
	Reported *int64 `json:"reported,omitzero"`
}

func (s *Service) Amend(ctx context.Context, p Principal, id string, a Amendment) (Run, error) {
	return s.mutate(ctx, p, id, a.Version, "run.amended", func(r *Run) error {
		if r.isTab() || r.Next.Status != agent.Waiting || len(r.Task.Steps) != 0 || s.now().UnixMilli() >= r.Deadline {
			return ErrConflict
		}
		in := r.Task.Input
		if a.Window == "" && a.Reported == nil {
			return agent.ErrInput
		}
		if a.Window != "" {
			if in.Window != "" && in.Window != a.Window {
				return ErrConflict
			}
			in.Window = a.Window
		}
		if a.Reported != nil {
			if in.Reported != nil && *in.Reported != *a.Reported {
				return ErrConflict
			}
			in.Reported = a.Reported
		}
		task, err := s.engine.Registry.Start(id, p.owner, in)
		if err != nil {
			return err
		}
		next, err := s.engine.Registry.Replay(task)
		if err != nil {
			return err
		}
		if next.Status != agent.Ready {
			return agent.ErrInput
		}
		task.WindowSource = r.Task.WindowSource
		r.Task, r.Next = task, next
		return nil
	})
}

// Cancel invalidates a worker's version immediately. Already issued reads
// may finish, but their observations can no longer be committed.
func (s *Service) Cancel(ctx context.Context, p Principal, id string, version int64) (Run, error) {
	return s.mutate(ctx, p, id, version, "run.cancelled", func(r *Run) error {
		switch r.Next.Status {
		case agent.Waiting, agent.Ready, agent.Approval:
			r.halt("cancelled")
			return nil
		default:
			return ErrConflict
		}
	})
}

func (s *Service) mutate(ctx context.Context, p Principal, id string, version int64, kind string, change func(*Run) error) (Run, error) {
	var result Run
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.owned(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		// Even a non-executing mutation must not extend a damaged journal.
		if _, err = readTrace(ctx, tx, r); err != nil {
			return err
		}
		if r.Version != version {
			return ErrConflict
		}
		if kind == "run.amended" && r.flow != nil && (r.flow.mode != "active" || r.SourceChanged) {
			return ErrConflict
		}
		if err := change(&r); err != nil {
			return err
		}
		if err := s.commit(ctx, tx, &r, kind); err != nil {
			return err
		}
		result = r
		return nil
	})
	if err != nil {
		return Run{}, err
	}
	return result, nil
}

// Events returns a bounded page and the status from the same snapshot. SSE
// consumers use the last sequence to resume, never a process-local queue.
func (s *Service) Events(ctx context.Context, p Principal, id string, after int64) ([]Record, agent.Status, error) {
	if after < 0 {
		return nil, "", agent.ErrInput
	}
	var events []Record
	var status agent.Status
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.owned(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		status = r.Next.Status
		tr, err := readTrace(ctx, tx, r)
		if err != nil {
			return err
		}
		if after > tr.Entries {
			return agent.ErrInput
		}
		rows, err := tx.QueryContext(ctx, `SELECT seq,at_ms,attempt,version,event FROM events WHERE run_id=? AND seq>? ORDER BY seq LIMIT 64`, id, after)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev Record
			var raw []byte
			if err := rows.Scan(&ev.Seq, &ev.At, &ev.Attempt, &ev.Version, &raw); err != nil {
				return err
			}
			if ev.Seq != after+1 || json.Unmarshal(raw, &ev.Event, json.RejectUnknownMembers(true)) != nil {
				return ErrCorrupt
			}
			events = append(events, ev)
			after = ev.Seq
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	return events, status, nil
}
