package control

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// Limits apply to one database. Pending includes waiting and approval tasks,
// so a flood of incomplete requests cannot sidestep admission control.
type Limits struct {
	Processes       int   `json:"processes"`
	TenantProcesses int   `json:"tenant_processes"`
	Pending         int   `json:"pending"`
	TenantPending   int   `json:"tenant_pending"`
	Active          int   `json:"active"`
	TenantActive    int   `json:"tenant_active"`
	RunUnits        int64 `json:"run_units"`
	DailyUnits      int64 `json:"tenant_daily_units"`
	ModelUnits      int64 `json:"model_units"`
}

func DefaultLimits() Limits {
	return Limits{Processes: 2, TenantProcesses: 1, Pending: 1024, TenantPending: 128, Active: 16, TenantActive: 4, RunUnits: 32, DailyUnits: 10000, ModelUnits: 8}
}

func (l Limits) valid() bool {
	return l.Processes >= l.TenantProcesses && l.TenantProcesses > 0 && l.Processes <= 16 && l.Pending >= l.TenantPending && l.TenantPending > 0 && l.Pending <= 100000 &&
		l.Active >= l.TenantActive && l.TenantActive > 0 && l.Active <= 128 && l.RunUnits > 0 &&
		l.RunUnits <= 1e9 && l.DailyUnits > 0 && l.DailyUnits <= 1e12 && l.ModelUnits > 0 && l.ModelUnits <= 1e8
}

const capacitySchema = `
CREATE INDEX IF NOT EXISTS runs_pending ON runs(tenant,deadline_ms)
 WHERE status IN ('ready','waiting','approval');
CREATE INDEX IF NOT EXISTS runs_leases ON runs(lease_ms,tenant) WHERE status='ready';
CREATE TABLE IF NOT EXISTS dispatch(
 turn INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL UNIQUE
);
CREATE TABLE IF NOT EXISTS reservations(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id), units INTEGER NOT NULL CHECK(units>=0)
);
CREATE TABLE IF NOT EXISTS daily(
 tenant TEXT NOT NULL, day TEXT NOT NULL, units INTEGER NOT NULL CHECK(units>=0),
 PRIMARY KEY(tenant,day)
) WITHOUT ROWID;
`

// admit runs after idempotency resolution but before creating any new row.
func (s *Service) admit(ctx context.Context, tx *sql.Tx, tenant string) error {
	return s.admitN(ctx, tx, tenant, 1)
}

func (s *Service) admitN(ctx context.Context, tx *sql.Tx, tenant string, n int) error {
	var all, own int
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE tenant=?)
  FROM runs WHERE status IN ('ready','waiting','approval','blocked')`, tenant).Scan(&all, &own)
	if err != nil {
		return err
	}
	if all+n > s.limits.Pending || own+n > s.limits.TenantPending {
		return agent.ErrLimit
	}
	return nil
}

// candidate reaps expired tasks first. Otherwise choose the least recently
// served eligible tenant, then that tenant's oldest waiting step. The turn
// counter is durable across processes rather than a goroutine-local cursor.
// Process slots also include cancelled or expired jobs until Wait or an
// operator confirms exit. A stale attempt must still be selectable so the
// worker can stop it without dispatching a duplicate.
func (s *Service) candidate(ctx context.Context, tx *sql.Tx, now int64) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT j.run_id FROM browser_jobs j JOIN runs r ON j.run_id=r.id
        WHERE j.phase='active' AND j.due_ms<=? AND r.status='waiting' ORDER BY j.due_ms LIMIT 1`, now).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE status IN ('ready','waiting','approval','blocked')
  AND deadline_ms<=? ORDER BY deadline_ms,rowid LIMIT 1`, now).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	err = tx.QueryRowContext(ctx, `WITH busy AS (
   SELECT tenant,count(*) AS n FROM runs WHERE status='ready' AND lease_ms>? GROUP BY tenant
  ), external_busy AS (
   SELECT x.tenant,count(*) AS n FROM processes AS p JOIN runs AS x ON p.run_id=x.id
    WHERE p.state IN ('reserved','launching','running') GROUP BY x.tenant
  )
  SELECT r.id FROM runs AS r
  LEFT JOIN busy AS b ON b.tenant=r.tenant
  LEFT JOIN external_busy AS eb ON eb.tenant=r.tenant
  LEFT JOIN processes AS p ON p.run_id=r.id
  LEFT JOIN dispatch AS d ON d.tenant=r.tenant
  LEFT JOIN workflow_tasks AS wt ON wt.run_id=r.id
  LEFT JOIN workflows AS wf ON wf.id=wt.workflow_id
  WHERE r.status='ready' AND r.lease_ms<=? AND coalesce(b.n,0)<?
    AND (wt.run_id IS NULL OR wf.mode='active')
    AND (SELECT coalesce(sum(n),0) FROM busy)<?
    AND (p.run_id IS NULL OR p.attempt>0 OR
         (coalesce(eb.n,0)<? AND (SELECT coalesce(sum(n),0) FROM external_busy)<?))
  ORDER BY coalesce(d.turn,0),r.updated_ms,r.rowid LIMIT 1`,
		now, now, s.limits.TenantActive, s.limits.Active, s.limits.TenantProcesses, s.limits.Processes).Scan(&id)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO dispatch(tenant) SELECT tenant FROM runs WHERE id=?`, id)
	return id, err
}

// reserve consumes one read unit plus a configured allowance for an entire
// planning route (including fallback). No refund on timeout, lease expiry
// or process death. Units bound opportunities to spend, not currency.
func (s *Service) reserve(ctx context.Context, tx *sql.Tx, r *Run, now time.Time) (int64, error) {
	charge := int64(1)
	if delegated(r.Task) || s.engine.NeedsModel(r.Task, r.Next) {
		charge += s.limits.ModelUnits
	}
	if r.Units+charge > s.limits.RunUnits {
		return 0, agent.ErrLimit
	}
	day := now.UTC().Format(time.DateOnly)
	tenant := r.Task.Owner.Tenant
	var used int64
	err := tx.QueryRowContext(ctx, "SELECT units FROM daily WHERE tenant=? AND day=?", tenant, day).Scan(&used)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if used+charge > s.limits.DailyUnits {
		return 0, agent.ErrLimit
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO daily(tenant,day,units) VALUES(?,?,?)
  ON CONFLICT(tenant,day) DO UPDATE SET units=units+excluded.units`, tenant, day, charge); err != nil {
		return 0, err
	}
	r.Units += charge
	_, err = tx.ExecContext(ctx, `INSERT INTO reservations(run_id,units) VALUES(?,?)
  ON CONFLICT(run_id) DO UPDATE SET units=excluded.units`, r.Task.ID, r.Units)
	return charge, err
}
