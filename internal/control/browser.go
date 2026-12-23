package control

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
)

const browserSchema = `
CREATE TABLE IF NOT EXISTS browser_jobs(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id), owner_hash TEXT NOT NULL,
 capability TEXT UNIQUE,phase TEXT NOT NULL CHECK(phase IN ('issued','active','finished')),
 due_ms INTEGER NOT NULL,body BLOB NOT NULL,checksum TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS browser_expiry ON browser_jobs(due_ms) WHERE phase='active';
`

// Only an authenticated owner can request a code. The extension exchanges
// that short-lived capability once. It never receives the user's API token.
type PairRequest struct {
	Version int64        `json:"version"`
	Plan    browser.Plan `json:"plan"`
}

// TabStatus is safe for the authenticated console. In particular, exposing
// progress never returns a selector, session capability or partial metrics.
type TabStatus struct {
	Phase     string `json:"phase"`
	Deadline  int64  `json:"deadline_ms"`
	Count     int    `json:"count"`
	Completed int    `json:"completed"`
	InFlight  bool   `json:"in_flight"`
}

type TabRequest struct {
	Index       int                  `json:"index"`
	Site        string               `json:"site,omitempty"`
	Observation *browser.Observation `json:"observation,omitzero"`
}
type TabReply struct {
	Secret   string          `json:"secret,omitempty"`
	Site     string          `json:"site,omitempty"`
	Deadline int64           `json:"deadline_ms,omitzero"`
	Next     *browser.Action `json:"next,omitzero"`
	Index    int             `json:"index"`
	Count    int             `json:"count"`
	Done     bool            `json:"done"`
}

type tabJob struct {
	ID      string           `json:"run_id"`
	Version int64            `json:"version"`
	Plan    browser.Plan     `json:"plan,omitempty"`
	Results browser.Evidence `json:"results"`
	Busy    bool             `json:"busy"`
}

func (r Run) isTab() bool { return r.Task.Input.Skill == browser.Skill }

func beforeDispatch(t agent.Task, next agent.Decision) agent.Decision {
	if t.Input.Skill == browser.Skill && len(t.Steps) == 0 && next.Status == agent.Ready {
		return browser.Waiting()
	}
	return next
}

func (s *Service) tabReady(ctx context.Context, tx *sql.Tx, r Run) error {
	if !r.isTab() || r.Next.Status != agent.Waiting || r.SourceChanged || r.Deadline <= s.now().UnixMilli() ||
		r.flow != nil && r.flow.mode != "active" {
		return ErrConflict
	}
	if _, err := readTrace(ctx, tx, r); err != nil {
		return err
	}
	return s.checkParents(ctx, tx, r)
}

func (s *Service) PairTab(ctx context.Context, p Principal, id string, in PairRequest) (TabReply, error) {
	if !in.Plan.Valid() {
		return TabReply{}, agent.ErrInput
	}
	var reply TabReply
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.owned(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		if r.Version != in.Version {
			return ErrConflict
		}
		if err = s.tabReady(ctx, tx, r); err != nil {
			return err
		}
		body, err := encode(tabJob{ID: id, Version: r.Version, Plan: in.Plan})
		if err != nil {
			return err
		}
		secret := rand.Text()
		due := min(r.Deadline, s.now().Add(2*time.Minute).UnixMilli())
		// A fresh unclaimed code invalidates its predecessor. An active tab,
		// even one with an ambiguous in-flight click, cannot be re-paired.
		res, err := tx.ExecContext(ctx, `INSERT INTO browser_jobs(run_id,owner_hash,capability,phase,due_ms,body,checksum)
         VALUES(?,?,?,'issued',?,?,?) ON CONFLICT(run_id) DO UPDATE SET owner_hash=excluded.owner_hash,
         capability=excluded.capability,due_ms=excluded.due_ms,body=excluded.body,checksum=excluded.checksum
         WHERE browser_jobs.phase='issued'`, id, p.hash, TokenHash(secret), due, body, digest(body))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		reply = TabReply{Secret: secret, Site: r.Task.Input.Ref, Deadline: due, Count: len(in.Plan)}
		return nil
	})
	if err != nil {
		return TabReply{}, err
	}
	return reply, nil
}

// Tab advances a single foreground document session. The private capability
// cannot read other tasks or issue new plans. Each action requires a live
// take before execution and a matching, single-use acknowledgement after it.
func (s *Service) Tab(ctx context.Context, secret, op string, in TabRequest) (TabReply, error) {
	if len(secret) < 24 || len(secret) > 128 {
		return TabReply{}, agent.ErrDenied
	}
	var reply TabReply
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		var id, ownerHash, phase, checksum string
		var body []byte
		var due int64
		hash := TokenHash(secret)
		err := tx.QueryRowContext(ctx, `SELECT run_id,owner_hash,phase,due_ms,body,checksum FROM browser_jobs WHERE capability=?`, hash).
			Scan(&id, &ownerHash, &phase, &due, &body, &checksum)
		if errors.Is(err, sql.ErrNoRows) {
			return agent.ErrDenied
		}
		if err != nil {
			return err
		}
		owner, ok := d.tokens[ownerHash]
		if !ok || due <= s.now().UnixMilli() {
			return agent.ErrDenied
		}
		r, err := s.owned(ctx, tx, d, Principal{owner: owner, hash: ownerHash}, id)
		if err != nil {
			return err
		}
		var job tabJob
		if digest(body) != checksum || json.Unmarshal(body, &job, json.RejectUnknownMembers(true)) != nil ||
			job.ID != id || job.Version != r.Version || !job.Plan.Valid() || len(job.Results) >= len(job.Plan) {
			return ErrCorrupt
		}
		if phase == "active" && op == "stop" && r.Next.Status == agent.Waiting {
			if in != (TabRequest{}) {
				return agent.ErrInput
			}
			if _, err = readTrace(ctx, tx, r); err != nil {
				return err
			}
			r.halt("cancelled")
			reply.Done = true
			return s.commit(ctx, tx, &r, "run.cancelled")
		}
		if err = s.tabReady(ctx, tx, r); err != nil {
			return err
		}
		index := len(job.Results)
		if in.Index != index || (in.Observation != nil) != (op == "ack") || (in.Site != "") != (op == "connect") {
			return ErrConflict
		}
		reply = TabReply{Site: r.Task.Input.Ref, Deadline: due, Count: len(job.Plan), Index: index}
		switch {
		case op == "connect" && phase == "issued":
			if in.Site != r.Task.Input.Ref {
				return agent.ErrDenied
			}
			reply.Secret = rand.Text()
			reply.Deadline = min(r.Deadline, s.now().Add(5*time.Minute).UnixMilli())
			hash = TokenHash(reply.Secret)
			phase = "active"
		case op == "take" && phase == "active" && !job.Busy:
			job.Busy = true
		case op == "ack" && phase == "active" && job.Busy:
			o := *in.Observation
			if o.Op != job.Plan[index].Op || !o.Valid() {
				return agent.ErrEvidence
			}
			job.Results = append(job.Results, o)
			job.Busy = false
			reply.Index++
			if o.Code != "ok" || len(job.Results) == len(job.Plan) {
				if !job.Results.Valid() {
					return agent.ErrEvidence
				}
				phase = "finished"
				reply.Done = true
				// Store only the normalized evidence after the session. No
				// selector, label, operator credential or site content remains.
				job.Plan = nil
				hash, ownerHash = "", ""
			}
		default:
			return ErrConflict
		}
		if !reply.Done {
			reply.Next = &job.Plan[reply.Index]
		}
		body, err = encode(job)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE browser_jobs SET owner_hash=?,capability=NULLIF(?,''),phase=?,due_ms=?,body=?,checksum=? WHERE run_id=?`,
			ownerHash, hash, phase, reply.Deadline, body, digest(body), id)
		if err != nil {
			return err
		}
		if reply.Done {
			r.Next, err = s.engine.Registry.Replay(r.Task)
			if err != nil {
				return err
			}
			r.tabProof = digest(body)
			return s.commit(ctx, tx, &r, "browser.received")
		}
		return nil
	})
	if err != nil {
		return TabReply{}, err
	}
	return reply, nil
}

// A browser step runs only after an attestation arrives. An interrupted
// worker can retry verification without repeating a click or opening Chrome.
func (s *Service) loadTab(ctx context.Context, tx *sql.Tx, r *Run) error {
	if !r.isTab() {
		return nil
	}
	var raw []byte
	var checksum, phase string
	var due int64
	err := tx.QueryRowContext(ctx, "SELECT body,checksum,phase,due_ms FROM browser_jobs WHERE run_id=?", r.Task.ID).Scan(&raw, &checksum, &phase, &due)
	if errors.Is(err, sql.ErrNoRows) {
		if r.Next.Status == agent.Ready || len(r.Task.Steps) > 0 {
			return ErrCorrupt
		}
		return nil
	}
	if err != nil {
		return err
	}
	var job tabJob
	if digest(raw) != checksum || json.Unmarshal(raw, &job, json.RejectUnknownMembers(true)) != nil ||
		job.ID != r.Task.ID || job.Version < 1 || due > r.Deadline {
		return ErrCorrupt
	}
	if phase != "finished" {
		// A partial result can only be a successful prefix of the original
		// user-authored plan. Never resume a missing or ambiguous click receipt.
		if r.Next.Status != agent.Waiting || job.Version != r.Version || !job.Plan.Valid() ||
			len(job.Results) >= len(job.Plan) || phase == "issued" && (job.Busy || len(job.Results) != 0) {
			return ErrCorrupt
		}
		for i, o := range job.Results {
			if !o.Valid() || o.Code != "ok" || o.Op != job.Plan[i].Op {
				return ErrCorrupt
			}
		}
		if phase == "issued" && s.now().UnixMilli() >= due {
			phase = "expired"
		}
		r.Browser = &TabStatus{Phase: phase, Deadline: due, Count: len(job.Plan), Completed: len(job.Results), InFlight: job.Busy}
		return nil
	}
	if !job.Results.Valid() || job.Busy || len(job.Plan) != 0 || job.Version >= r.Version || r.Next.Status == agent.Waiting {
		return ErrCorrupt
	}
	if len(r.Task.Steps) > 0 {
		body, err := encode(job.Results)
		if err != nil || string(body) != r.Task.Steps[0].Fact.Values["observations"] {
			return ErrCorrupt
		}
	}
	r.tabProof, r.observations = checksum, job.Results
	return nil
}
