package control

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
)

// initialize makes the first checkpoint format upgrade atomic. Historical
// events predate trace heads. Establish their baseline only once. Never
// rebuild a missing checksum automatically on subsequent opens.
func initialize(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 5 {
		return ErrCorrupt
	}
	if _, err = tx.ExecContext(ctx, schema+capacitySchema+approvalSchema+workflowSchema+processSchema+browserSchema); err != nil {
		return err
	}
	if version == 0 {
		if err = seedHeads(ctx, tx); err != nil {
			return err
		}
	}
	// Older binaries reject unknown manifest fields and must not quarantine
	// a workflow carrying provenance they cannot decode.
	if version < 5 {
		if _, err = tx.ExecContext(ctx, "PRAGMA user_version=5"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func seedHeads(ctx context.Context, tx *sql.Tx) error {
	// Page by rowid rather than accumulating an entire installation in memory.
	var cursor int64
	for {
		var id string
		err := tx.QueryRowContext(ctx, "SELECT rowid,id FROM runs WHERE rowid>? ORDER BY rowid LIMIT 1", cursor).Scan(&cursor, &id)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT seq,at_ms,attempt,version,event FROM events WHERE run_id=? ORDER BY seq", id)
		if err != nil {
			return err
		}
		var last int64
		var head string
		for rows.Next() {
			var rec Record
			var raw []byte
			if err = rows.Scan(&rec.Seq, &rec.At, &rec.Attempt, &rec.Version, &raw); err != nil {
				return errors.Join(err, rows.Close())
			}
			if rec.Seq != last+1 || json.Unmarshal(raw, &rec.Event) != nil {
				return errors.Join(ErrCorrupt, rows.Close())
			}
			last = rec.Seq
			head = chain(head, id, rec, raw)
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if last == 0 {
			return ErrCorrupt
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO trace_heads(run_id,seq,checksum) VALUES(?,?,?)", id, last, head); err != nil {
			return err
		}
	}
}
