package control

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kobe148/kea-agent/agent"
)

// WorkflowIndex deliberately omits status. Pause is a command, while the
// current outcome is derived from verified child journals on the detail page.
type WorkflowIndex struct {
	ID      string `json:"id"`
	Created int64  `json:"created_ms"`
	Count   int    `json:"tasks"`
	First   string `json:"first_skill"`
}

// Workflows bounds the transaction even if a user has a very long history.
// A revoked resource hides the entire entry. Callers can still open older
// workflows directly by ID under the same permissions.
func (s *Service) Workflows(ctx context.Context, p Principal) ([]WorkflowIndex, error) {
	var result []WorkflowIndex
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.current(p) {
			return agent.ErrDenied
		}
		ids, err := recent(ctx, tx, `SELECT id FROM workflows WHERE tenant=? AND actor=? AND mode<>'corrupt'
            ORDER BY created_ms DESC,rowid DESC LIMIT 30`, p.owner.Tenant, p.owner.Actor)
		if err != nil {
			return err
		}
		for _, id := range ids {
			m, err := loadManifest(ctx, tx, p.owner, id)
			if errors.Is(err, ErrCorrupt) {
				continue
			}
			if err != nil {
				return err
			}
			if m.permits(d) {
				result = append(result, WorkflowIndex{ID: m.ID, Created: m.created, Count: len(m.Tasks), First: m.Tasks[0].Skill})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Close a bounded index cursor before accessing any checkpoint on the same
// SQLite connection. All callers supply a static query with an explicit LIMIT.
func recent(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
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

// An artifact is an immutable, machine-readable outcome. Include only
// execution metadata and receipts. Keep raw facts, resource references,
// model text, paths, prompts and tokens outside the downloadable file.
type artifactTask struct {
	Name     string       `json:"name"`
	Needs    []string     `json:"needs"`
	RunID    string       `json:"run_id"`
	Skill    string       `json:"skill"`
	Mode     string       `json:"data_mode"`
	Status   agent.Status `json:"status"`
	Reason   string       `json:"reason"`
	Checksum string       `json:"event_checksum"`
	Attempts int64        `json:"attempts"`
	Units    int64        `json:"reserved_units"`
	Meter    Meter        `json:"usage"`
}

// Artifact verifies current access and every receipt before exporting.
// The returned digest covers exactly the bytes written by the HTTP server.
func (s *Service) Artifact(ctx context.Context, p Principal, id string) ([]byte, string, error) {
	w, err := s.GetWorkflow(ctx, p, id)
	if err != nil {
		return nil, "", err
	}
	if !w.terminal() {
		return nil, "", ErrConflict
	}
	report := struct {
		Format string         `json:"format"`
		ID     string         `json:"id"`
		Status string         `json:"status"`
		Tasks  []artifactTask `json:"tasks"`
	}{Format: "kea.workflow/v1", ID: id, Status: w.Status}
	for _, n := range w.Tasks {
		report.Tasks = append(report.Tasks, artifactTask{Name: n.Name, Needs: n.Needs, RunID: n.RunID, Skill: n.Skill, Mode: n.Mode,
			Status: n.Status, Reason: n.Reason, Checksum: n.Checksum, Attempts: n.Attempts, Units: n.Units, Meter: n.Meter})
	}
	raw, err := encode(report)
	if err != nil {
		return nil, "", err
	}
	return raw, digest(raw), nil
}
