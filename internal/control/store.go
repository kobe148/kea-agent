package control

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/internal/orchestration"
	"github.com/kobe148/kea-agent/internal/privatefs"
	_ "modernc.org/sqlite" // Pure Go driver, registered as "sqlite".
)

var (
	ErrConflict = errors.New("version or idempotency conflict")
	ErrNotFound = errors.New("task not found")
	ErrLease    = errors.New("expired lease")
	ErrCorrupt  = errors.New("inconsistent checkpoint")
)

// Service owns one database handle. SQLite serializes writes. The engine
// runs outside that critical section, so multiple workers can be in flight.
type Service struct {
	db       *sql.DB
	access   *Access
	engine   agent.Engine
	now      func() time.Time
	lease    time.Duration
	lifetime time.Duration
	limits   Limits
	triggers map[triggerKey]Trigger
}

const schema = `
CREATE TABLE IF NOT EXISTS runs(
 id TEXT PRIMARY KEY NOT NULL, tenant TEXT NOT NULL, actor TEXT NOT NULL,
 idem TEXT NOT NULL, request_hash TEXT NOT NULL,
 task BLOB NOT NULL, checksum TEXT NOT NULL, status TEXT NOT NULL, stop TEXT NOT NULL,
 version INTEGER NOT NULL, attempt INTEGER NOT NULL, lease_ms INTEGER NOT NULL,
 created_ms INTEGER NOT NULL, updated_ms INTEGER NOT NULL, deadline_ms INTEGER NOT NULL,
 UNIQUE(tenant,actor,idem)
);
CREATE INDEX IF NOT EXISTS runs_owner ON runs(tenant,actor,created_ms);
CREATE INDEX IF NOT EXISTS runs_offers ON runs(tenant,deadline_ms) WHERE status='approval';
CREATE INDEX IF NOT EXISTS runs_ready ON runs(status,updated_ms,lease_ms);
CREATE TABLE IF NOT EXISTS turns(
 ordinal INTEGER PRIMARY KEY, run_id TEXT NOT NULL UNIQUE REFERENCES runs(id),
 tenant TEXT NOT NULL, actor TEXT NOT NULL, skill TEXT NOT NULL, ref TEXT NOT NULL, thread TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS turns_scope ON turns(tenant,actor,skill,ref,thread,ordinal DESC);
CREATE TABLE IF NOT EXISTS trace_heads(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id), seq INTEGER NOT NULL, checksum TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events(
 run_id TEXT NOT NULL REFERENCES runs(id), seq INTEGER NOT NULL,
 at_ms INTEGER NOT NULL, attempt INTEGER NOT NULL, version INTEGER NOT NULL,
 event BLOB NOT NULL, PRIMARY KEY(run_id,seq)
) WITHOUT ROWID;
`

// prepareDB validates the fixed names used by SQLite before the first
// driver call. SQLite reopens these by path. The directory and its parents
// must remain under the operator's exclusive control for the whole run.
func prepareDB(path string) error {
	root, err := privatefs.OpenDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	for _, suffix := range []string{"-journal", "-wal", "-shm", ""} {
		st, err := root.Lstat(name + suffix)
		if errors.Is(err, os.ErrNotExist) {
			if suffix != "" {
				continue
			}
			// Another server may win the first-open race. Validate its file
			// just like an existing database without ever truncating it.
			if err = privatefs.Create(root, name, nil); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			st, err = root.Lstat(name)
		}
		if err != nil || !privatefs.Regular(st) {
			return agent.ErrPolicy
		}
	}
	return nil
}

// Open creates a private database in an operator-controlled directory.
// Escape the path as a URI so a filename cannot inject SQLite pragmas.
func Open(ctx context.Context, path string, a *Access, e agent.Engine) (*Service, error) {
	return OpenWithLimits(ctx, path, a, e, DefaultLimits())
}

// OpenWithLimits applies the supplied admission and budget policy at startup.
func OpenWithLimits(ctx context.Context, path string, a *Access, e agent.Engine, limits Limits, rules ...Trigger) (*Service, error) {
	if a == nil || e.Registry == nil || path == "" || !limits.valid() {
		return nil, agent.ErrPolicy
	}
	triggers, err := compileTriggers(e.Registry, rules)
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = prepareDB(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_busy_timeout=3000&_journal_mode=WAL&_synchronous=FULL&_foreign_keys=1&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = initialize(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if e.Timeout <= 0 {
		e.Timeout = 5 * time.Second
	}
	return &Service{triggers: triggers, limits: limits, db: db, access: a, engine: e, now: time.Now, lease: e.Timeout + 5*time.Second, lifetime: 30 * time.Minute}, nil
}

func (s *Service) Close() error { return s.db.Close() }

// inTx linearizes a policy replacement with a database commit. Acquire the
// connection before the read lock so a slow database never blocks revocation
// just because a large queue of request handlers is waiting for a connection.
func (s *Service) inTx(ctx context.Context, fn func(*sql.Tx, directory) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	s.access.mu.RLock()
	defer s.access.mu.RUnlock()
	if err = fn(tx, s.access.data); err != nil {
		return err
	}
	return tx.Commit()
}

// Run is a verified projection. Never store a model's answer as truth. The
// decision is derived again from the checkpoint and an optional host stop.
type Run struct {
	Browser       *TabStatus `json:"browser,omitzero"`
	tabProof      string
	observations  browser.Evidence
	Process       *Process `json:"process,omitzero"`
	WorkflowID    string   `json:"workflow_id,omitempty"`
	Node          string   `json:"node,omitempty"`
	flow          *manifest
	SourceChanged bool           `json:"source_changed,omitzero"`
	Action        *Receipt       `json:"action,omitzero"`
	Task          agent.Task     `json:"task"`
	Next          agent.Decision `json:"next"`
	Version       int64          `json:"version"`
	Attempts      int64          `json:"attempts"`
	Units         int64          `json:"reserved_units"`
	Created       int64          `json:"created_ms"`
	Updated       int64          `json:"updated_ms"`
	Deadline      int64          `json:"deadline_ms"`
	leaseUntil    int64
	stop          string
}

// Record is the durable stream envelope. Sequence numbers are local to a run
// and monotonically increase even if a worker crashes during the next step.
type Record struct {
	Seq     int64       `json:"seq"`
	At      int64       `json:"at_ms"`
	Attempt int64       `json:"attempt"`
	Version int64       `json:"version"`
	Event   agent.Event `json:"event"`
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func encode(v any) ([]byte, error) { return json.Marshal(v, json.Deterministic(true)) }

// load detects accidental corruption before checking domain invariants.
// The checksum is not an authenticity proof against a malicious DB writer.
func (s *Service) load(ctx context.Context, tx *sql.Tx, id string) (Run, error) {
	var r Run
	var raw []byte
	var checksum, key string
	var o agent.Owner
	var status agent.Status
	err := tx.QueryRowContext(ctx, `SELECT idem,coalesce((SELECT workflow_id FROM workflow_tasks WHERE run_id=runs.id),''),task,checksum,tenant,actor,status,stop,version,attempt,lease_ms,
  created_ms,updated_ms,deadline_ms,coalesce((SELECT units FROM reservations WHERE run_id=runs.id),0) FROM runs WHERE id=?`, id).
		Scan(&key, &r.WorkflowID, &raw, &checksum, &o.Tenant, &o.Actor, &status, &r.stop, &r.Version, &r.Attempts, &r.leaseUntil, &r.Created, &r.Updated, &r.Deadline, &r.Units)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	if digest(raw) != checksum || json.Unmarshal(raw, &r.Task, json.RejectUnknownMembers(true)) != nil ||
		r.Task.ID != id || r.Task.Owner != o || r.Version < 1 || r.Attempts < 0 {
		return Run{}, ErrCorrupt
	}
	if err := r.bind(ctx, tx, key); err != nil {
		return Run{}, err
	}
	r.Next, err = s.engine.Registry.Replay(r.Task)
	if err != nil {
		return Run{}, ErrCorrupt
	}
	if r.stop == "approved" || r.stop == "rejected" {
		if err := loadReceipt(ctx, tx, &r); err != nil {
			return Run{}, err
		}
	} else if r.stop != "" {
		if r.Next.Status != agent.Ready && r.Next.Status != agent.Waiting && r.Next.Status != agent.Approval {
			return Run{}, ErrCorrupt
		}
		r.halt(r.stop)
	}
	if status == agent.Waiting && r.isTab() {
		r.Next = beforeDispatch(r.Task, r.Next)
	}
	if status == orchestration.Blocked {
		if r.flow == nil || r.Attempts != 0 || r.Version != 1 || (r.Next.Status != agent.Ready && r.Next.Status != agent.Waiting) {
			return Run{}, ErrCorrupt
		}
		r.Next = heldDecision()
	}
	r.SourceChanged = !s.engine.Registry.Current(r.Task)
	if r.Next.Status != status {
		return Run{}, ErrCorrupt
	}
	if err := s.loadTab(ctx, tx, &r); err != nil {
		return Run{}, err
	}
	if err := s.loadProcess(ctx, tx, &r); err != nil {
		return Run{}, err
	}
	return r, nil
}

func (r *Run) halt(code string) {
	r.stop = code
	r.Next = agent.Decision{Status: agent.Review, Reason: code}
	if code == "cancelled" {
		r.Next.Status = agent.Cancelled
	}
}

func (s *Service) append(ctx context.Context, tx *sql.Tx, r Run, ev agent.Event) error {
	raw, err := encode(ev)
	if err != nil {
		return err
	}
	var last int64
	var head string
	err = tx.QueryRowContext(ctx, "SELECT seq,checksum FROM trace_heads WHERE run_id=?", r.Task.ID).Scan(&last, &head)
	if errors.Is(err, sql.ErrNoRows) && ev.Kind != "run.created" {
		return ErrCorrupt
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rec := Record{Seq: last + 1, At: s.now().UnixMilli(), Attempt: r.Attempts, Version: r.Version, Event: ev}
	_, err = tx.ExecContext(ctx, "INSERT INTO events(run_id,seq,at_ms,attempt,version,event) VALUES(?,?,?,?,?,?)", r.Task.ID, rec.Seq, rec.At, rec.Attempt, rec.Version, raw)
	if err != nil {
		return err
	}
	checksum := chain(head, r.Task.ID, rec, raw)
	_, err = tx.ExecContext(ctx, `INSERT INTO trace_heads(run_id,seq,checksum) VALUES(?,?,?)
 ON CONFLICT(run_id) DO UPDATE SET seq=excluded.seq,checksum=excluded.checksum`, r.Task.ID, rec.Seq, checksum)
	return err
}

// commit updates the checkpoint and appends its outcome in a single transaction.
// A claimant must first compare its attempt, version and lease to the live row.
func (s *Service) commit(ctx context.Context, tx *sql.Tx, r *Run, kind string) error {
	if err := s.persist(ctx, tx, r, kind); err != nil {
		return err
	}
	if r.flow != nil && !orchestration.Pending(r.Next.Status) {
		err := s.coordinate(ctx, tx, r.flow)
		if errors.Is(err, ErrCorrupt) && kind == "run.halted" {
			// A broken sibling must not leave this job at the head of the
			// queue on every expiry or policy revocation.
			return quarantine(ctx, tx, r.Task.ID)
		}
		return err
	}
	return nil
}

// persist applies one transition. The coordinator calls this directly while
// walking the graph so fan-out cannot recursively rescan the same children.
func (s *Service) persist(ctx context.Context, tx *sql.Tx, r *Run, kind string) error {
	raw, err := encode(r.Task)
	if err != nil {
		return err
	}
	r.Updated = s.now().UnixMilli()
	res, err := tx.ExecContext(ctx, `UPDATE runs SET task=?,checksum=?,status=?,stop=?,version=version+1,
  updated_ms=?,lease_ms=0 WHERE id=? AND version=? AND attempt=?`,
		raw, digest(raw), r.Next.Status, r.stop, r.Updated, r.Task.ID, r.Version, r.Attempts)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrConflict
	}
	r.Version++
	r.leaseUntil = 0
	outcome := agent.Event{Kind: kind, Code: r.Next.Reason, Step: len(r.Task.Steps)}
	if kind == "browser.received" {
		outcome.Proof = r.tabProof
	}
	if r.isTab() && !orchestration.Pending(r.Next.Status) {
		r.Browser = nil
		if _, err := tx.ExecContext(ctx, "DELETE FROM browser_jobs WHERE run_id=? AND phase<>'finished'", r.Task.ID); err != nil {
			return err
		}
	}
	if r.Action != nil {
		b, err := encode(r.Action)
		if err != nil {
			return err
		}
		outcome.Proof = digest(b)
	}
	return s.append(ctx, tx, *r, outcome)
}
