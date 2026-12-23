package control

import (
	"context"
	"database/sql"
	"uuid"

	"github.com/kobe148/kea-agent/agent"
)

// prepare snapshots memory once under the submission transaction, after the
// idempotency lookup. A retry or lease renewal can never import a newer turn.
func (s *Service) prepare(ctx context.Context, tx *sql.Tx, o agent.Owner, in agent.Input) (agent.Task, error) {
	if in.ReuseWindow && (in.Thread == "" || in.Skill != "reconcile") {
		return agent.Task{}, agent.ErrInput
	}
	if in.Thread != "" && !identifier.MatchString(in.Thread) {
		return agent.Task{}, agent.ErrInput
	}
	task, err := s.engine.Registry.Start(uuid.NewV4().String(), o, in)
	if err == nil && delegated(task) && task.Snapshot == "" {
		return agent.Task{}, agent.ErrDenied
	}
	if err != nil || in.Thread == "" {
		return task, err
	}

	ids, err := recentIDs(ctx, tx, o, in)
	if err != nil {
		return agent.Task{}, err
	}
	for i, id := range ids {
		previous, err := s.load(ctx, tx, id)
		if err != nil {
			return agent.Task{}, err
		}
		past := previous.Task.Input
		// Recheck the index against the actual checkpoint. A damaged index must
		// never allow a cross-tenant, cross-actor or cross-object memory read.
		if previous.Task.Owner != o || past.Skill != in.Skill || past.Thread != in.Thread || past.Ref != in.Ref {
			return agent.Task{}, ErrCorrupt
		}
		if previous.Next.Status != agent.Done || previous.Task.Edition != task.Edition || previous.SourceChanged {
			break
		}
		// The checkpoint alone is insufficient. A partial restore may have
		// lost the evidence trail behind the remembered outcome or date.
		if _, err = readTrace(ctx, tx, previous); err != nil {
			return agent.Task{}, err
		}
		if i == 0 && in.ReuseWindow && in.Window == "" && past.Window != "" {
			task.Input.Window = past.Window
			task.WindowSource = id
		}
		// A correction invalidates the old outcome. Do not skip over the
		// correction to find a convenient older match. Never inherit a number.
		if task.Input.Window != past.Window || past.Question != in.Question || !sameAmount(past.Reported, in.Reported) {
			break
		}
		turn := agent.Turn{Outcome: previous.Next.Reason}
		for _, step := range previous.Task.Steps {
			turn.Tools = append(turn.Tools, step.Fact.Tool)
		}
		task.Memory = append(task.Memory, turn)
	}
	return task, nil
}

func sameAmount(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }

// Close the cursor before loading individual checkpoints on the same SQLite
// connection. Order by submission, not completion, so a slow old job cannot
// silently supersede a more recent correction.
func recentIDs(ctx context.Context, tx *sql.Tx, o agent.Owner, in agent.Input) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT run_id FROM turns WHERE tenant=? AND actor=? AND skill=? AND ref=? AND thread=?
  ORDER BY ordinal DESC LIMIT ?`, o.Tenant, o.Actor, in.Skill, in.Ref, in.Thread, agent.MaxTurns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
