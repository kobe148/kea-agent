package control

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"
	"uuid"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

const workflowSchema = `
CREATE TABLE IF NOT EXISTS workflows(
 id TEXT PRIMARY KEY NOT NULL,tenant TEXT NOT NULL,actor TEXT NOT NULL,idem TEXT NOT NULL,
 request_hash TEXT NOT NULL,plan BLOB NOT NULL,checksum TEXT NOT NULL,created_ms INTEGER NOT NULL,
 mode TEXT NOT NULL CHECK(mode IN ('active','paused','cancelled','corrupt')),
 revision INTEGER NOT NULL,UNIQUE(tenant,actor,idem)
);
CREATE INDEX IF NOT EXISTS workflows_owner ON workflows(tenant,actor,created_ms DESC);
CREATE TABLE IF NOT EXISTS workflow_tasks(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id),
 workflow_id TEXT NOT NULL REFERENCES workflows(id)
);
CREATE INDEX IF NOT EXISTS workflow_members ON workflow_tasks(workflow_id);
CREATE INDEX IF NOT EXISTS runs_blocked ON runs(deadline_ms) WHERE status='blocked';
`

// Each binding is immutable. Only the child checkpoint contains business
// arguments. Edges refer to local names, never to arbitrary existing run IDs.
type binding struct {
	Name  string   `json:"name"`
	Needs []string `json:"needs,omitempty"`
	RunID string   `json:"run_id"`
	Resource
}

type manifest struct {
	Origin *Origin     `json:"origin,omitzero"`
	ID     string      `json:"id"`
	Owner  agent.Owner `json:"owner"`
	Hash   string      `json:"hash"`
	Tasks  []binding   `json:"tasks"`
	// The control revision changes only on owner commands. A worker updating
	// an unrelated step cannot invalidate a user's pause or cancel request.
	mode     string
	revision int64
	created  int64
}

func heldDecision() agent.Decision {
	return agent.Decision{Status: orchestration.Blocked, Reason: "await_dependencies"}
}

func (m *manifest) permits(d directory) bool {
	for _, b := range m.Tasks {
		if !d.read[m.Owner][b.Resource] {
			return false
		}
	}
	return true
}

func (r Run) permitted(d directory) bool {
	return d.permits(r.Task.Owner, r.Task.Input) && (r.flow == nil || r.flow.permits(d))
}

// All reads bind the plan to the owner before decoding it. A partially
// restored database must not move a node to a different graph or owner.
func loadManifest(ctx context.Context, tx *sql.Tx, owner agent.Owner, id string) (*manifest, error) {
	var m manifest
	var raw []byte
	var checksum, hash string
	err := tx.QueryRowContext(ctx, `SELECT plan,checksum,request_hash,mode,revision,created_ms
        FROM workflows WHERE id=? AND tenant=? AND actor=?`, id, owner.Tenant, owner.Actor).
		Scan(&raw, &checksum, &hash, &m.mode, &m.revision, &m.created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if digest(raw) != checksum || json.Unmarshal(raw, &m, json.RejectUnknownMembers(true)) != nil ||
		m.ID != id || m.Owner != owner || m.Hash != hash || len(m.Tasks) < 1 || len(m.Tasks) > orchestration.MaxTasks ||
		m.mode == "corrupt" || m.revision < 1 {
		return nil, ErrCorrupt
	}
	return &m, nil
}

// The internal idempotency namespace contains a slash, which an HTTP client
// cannot supply. A missing membership row cannot turn a child into a free run.
func (r *Run) bind(ctx context.Context, tx *sql.Tx, key string) error {
	if r.WorkflowID == "" {
		if !identifier.MatchString(key) {
			return ErrCorrupt
		}
		return nil
	}
	m, err := loadManifest(ctx, tx, r.Task.Owner, r.WorkflowID)
	if errors.Is(err, ErrNotFound) {
		return ErrCorrupt
	}
	if err != nil {
		return err
	}
	for _, b := range m.Tasks {
		if b.RunID == r.Task.ID && key == m.ID+"/"+b.Name && b.Skill == r.Task.Input.Skill && b.Ref == r.Task.Input.Ref {
			r.flow = m
			r.Node = b.Name
			return nil
		}
	}
	return ErrCorrupt
}

// SubmitWorkflow reserves all slots and pins every skill revision in one
// transaction. A failed last node rolls back the graph and the other tasks.
func (s *Service) SubmitWorkflow(ctx context.Context, p Principal, key string, spec orchestration.Spec) (Workflow, bool, error) {
	if !identifier.MatchString(key) {
		return Workflow{}, false, agent.ErrInput
	}
	return s.submitGraph(ctx, p, key, spec, nil, time.Time{})
}

func (s *Service) submitGraph(ctx context.Context, p Principal, key string, spec orchestration.Spec, source *Origin, expires time.Time) (Workflow, bool, error) {
	tasks, err := spec.Order()
	if err != nil {
		return Workflow{}, false, err
	}
	raw, err := encode(spec)
	if err != nil || len(raw) > 16<<10 {
		return Workflow{}, false, agent.ErrInput
	}
	hash := digest(raw)
	if source != nil {
		// A changed trigger configuration cannot silently reinterpret the same
		// event. Keep the original idempotency hash for direct submissions.
		origin, err := encode(source)
		if err != nil {
			return Workflow{}, false, agent.ErrInput
		}
		hash = digest(append(origin, raw...))
	}
	var result Workflow
	created := false
	err = s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.maySubmit(p, source) {
			return agent.ErrDenied
		}
		for _, t := range tasks {
			if !d.permits(p.owner, t.Input) {
				return agent.ErrDenied
			}
		}
		var id, prior string
		err := tx.QueryRowContext(ctx, `SELECT id,request_hash FROM workflows WHERE tenant=? AND actor=? AND idem=?`,
			p.owner.Tenant, p.owner.Actor, key).Scan(&id, &prior)
		switch {
		case err == nil:
			if prior != hash {
				return ErrConflict
			}
		case errors.Is(err, sql.ErrNoRows):
			// A late retry may read its prior result but cannot backfill a
			// missed interval. Recheck after waiting for the database lock.
			if !expires.IsZero() && !s.now().Before(expires) {
				return ErrConflict
			}
			id, err = s.createGraph(ctx, tx, p.owner, key, hash, tasks, source)
			if err != nil {
				return err
			}
			created = true
		default:
			return err
		}
		result, err = s.workflowForOwner(ctx, tx, d, p.owner, id)
		if p.trigger != "" {
			// An adapter receives an idempotency receipt only. In particular
			// it cannot recover node IDs, answers or evidence by retrying.
			result = Workflow{ID: result.ID, Status: result.Status, Origin: result.Origin}
		}
		return err
	})
	if err != nil {
		return Workflow{}, false, err
	}
	return result, created, nil
}

func (s *Service) createGraph(ctx context.Context, tx *sql.Tx, o agent.Owner, key, hash string, tasks []orchestration.Task, source *Origin) (string, error) {
	if err := s.admitN(ctx, tx, o.Tenant, len(tasks)); err != nil {
		return "", err
	}
	m := manifest{ID: uuid.NewV4().String(), Owner: o, Hash: hash, Origin: source}
	for _, t := range tasks {
		task, err := s.prepare(ctx, tx, o, t.Input)
		if err != nil {
			return "", err
		}
		child, err := s.insertRun(ctx, tx, task, m.ID+"/"+t.Name, hash, len(t.Needs) > 0)
		if err != nil {
			return "", err
		}
		if !orchestration.Pending(child.Next.Status) {
			return "", agent.ErrInput
		}
		m.Tasks = append(m.Tasks, binding{Name: t.Name, Needs: t.Needs, RunID: task.ID, Resource: Resource{Skill: t.Input.Skill, Ref: t.Input.Ref}})
	}
	raw, err := encode(m)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO workflows(id,tenant,actor,idem,request_hash,plan,checksum,created_ms,mode,revision)
        VALUES(?,?,?,?,?,?,?,?,'active',1)`, m.ID, o.Tenant, o.Actor, key, hash, raw, digest(raw), s.now().UnixMilli())
	if err != nil {
		return "", err
	}
	for _, b := range m.Tasks {
		if _, err = tx.ExecContext(ctx, "INSERT INTO workflow_tasks(run_id,workflow_id) VALUES(?,?)", b.RunID, m.ID); err != nil {
			return "", err
		}
	}
	return m.ID, nil
}

// verifiedChild checks both directions of the relationship and the full
// evidence chain before a predecessor's completion is trusted.
func (s *Service) verifiedChild(ctx context.Context, tx *sql.Tx, m *manifest, b binding) (Run, Trace, error) {
	r, err := s.load(ctx, tx, b.RunID)
	if errors.Is(err, ErrNotFound) {
		err = ErrCorrupt
	}
	if err != nil {
		return Run{}, Trace{}, err
	}
	if r.WorkflowID != m.ID || r.Node != b.Name || r.Task.Owner != m.Owner {
		return Run{}, Trace{}, ErrCorrupt
	}
	tr, err := readTrace(ctx, tx, r)
	return r, tr, err
}

// coordinate runs inside the same write transaction as the terminal event.
// One topological pass propagates a failed branch through every descendant.
// Independent paths remain dispatchable. Releasing a join never spawns work
// directly, so tenant fairness, leases and budget still apply to every step.
func (s *Service) coordinate(ctx context.Context, tx *sql.Tx, m *manifest) error {
	states := make(map[string]agent.Status, len(m.Tasks))
	for _, b := range m.Tasks {
		r, _, err := s.verifiedChild(ctx, tx, m, b)
		if err != nil {
			return err
		}
		if r.Next.Status == orchestration.Blocked {
			switch orchestration.Gate(b.Needs, states) {
			case agent.Review:
				r.halt("dependency_failed")
				if err := s.persist(ctx, tx, &r, "run.halted"); err != nil {
					return err
				}
			case agent.Ready:
				r.Next, err = s.engine.Registry.Replay(r.Task)
				if err != nil {
					return err
				}
				r.Next = beforeDispatch(r.Task, r.Next)
				if err := s.persist(ctx, tx, &r, "run.released"); err != nil {
					return err
				}
			}
		}
		states[b.Name] = r.Next.Status
	}
	return nil
}

// A service restart may have changed a source after its predecessor finished.
// Verify graph integrity, then require current revisions for the transitive
// dependencies ahead of a read or a local effect.
// A changed revision requires a fresh run with a fresh idempotency key.
func (s *Service) checkParents(ctx context.Context, tx *sql.Tx, r Run) error {
	if r.flow == nil {
		return nil
	}
	required := map[string]bool{r.Node: true}
	for _, b := range slices.Backward(r.flow.Tasks) {
		if !required[b.Name] {
			// A corrupt held sibling cannot be discovered by its own lease.
			// Check it before the worker can issue a read that would be lost.
			if _, _, err := s.verifiedChild(ctx, tx, r.flow, b); err != nil {
				return err
			}
			continue
		}
		if b.Name != r.Node {
			parent, _, err := s.verifiedChild(ctx, tx, r.flow, b)
			if err != nil {
				return err
			}
			if parent.Next.Status != agent.Done {
				return ErrCorrupt
			}
			if parent.SourceChanged {
				return agent.ErrChanged
			}
		}
		for _, name := range b.Needs {
			required[name] = true
		}
		delete(required, b.Name)
	}
	if len(required) != 0 {
		return ErrCorrupt
	}
	return nil
}
