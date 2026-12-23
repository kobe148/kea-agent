package control

import (
	"context"
	"database/sql"
	"errors"
	"uuid"

	"github.com/kobe148/kea-agent/agent"
)

const approvalSchema = `
CREATE TABLE IF NOT EXISTS approvals(
 run_id TEXT PRIMARY KEY NOT NULL REFERENCES runs(id),
 reviewer TEXT NOT NULL, decision TEXT NOT NULL CHECK(decision IN ('approve','reject')),
 version INTEGER NOT NULL, digest TEXT NOT NULL, at_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS tickets(
 id TEXT PRIMARY KEY NOT NULL, run_id TEXT UNIQUE NOT NULL REFERENCES approvals(run_id),
 tenant TEXT NOT NULL, ref TEXT NOT NULL, window TEXT NOT NULL, summary TEXT NOT NULL
);
`

// Proposal is the full human-visible effect. The reviewer can see the
// proposed summary but has no implicit access to the owner's task or thread.
type Proposal struct {
	ID      string `json:"run_id"`
	Version int64  `json:"version"`
	Expires int64  `json:"expires_ms"`
	Action  string `json:"action"`
	Ref     string `json:"ref"`
	Window  string `json:"window"`
	Summary string `json:"summary"`
	Digest  string `json:"digest"`
}

type Vote struct {
	Version  int64  `json:"version"`
	Digest   string `json:"digest"`
	Decision string `json:"decision"`
}

type Receipt struct {
	Vote
	Reviewer string `json:"reviewer"`
	At       int64  `json:"at_ms"`
	Ticket   string `json:"ticket_id,omitempty"`
}

// proposal binds the visible action, all underlying receipts, task owner,
// policy edition and deadline. A correction requires a completely new vote.
func proposal(r Run) (Proposal, error) {
	if r.Task.Input.Skill != "incident" || r.Next.Status != agent.Approval || r.Next.Reason != "propose_ticket" {
		return Proposal{}, ErrConflict
	}
	p := Proposal{ID: r.Task.ID, Version: r.Version, Expires: r.Deadline, Action: "create_local_ticket",
		Ref: r.Task.Input.Ref, Window: r.Task.Input.Window, Summary: r.Next.Answer}
	b, err := encode(struct {
		Effect Proposal
		Task   agent.Task
	}{p, r.Task})
	if err != nil {
		return Proposal{}, err
	}
	p.Digest = digest(b)
	return p, nil
}

func (s *Service) reviewable(ctx context.Context, tx *sql.Tx, d directory, p Principal, id string) (Run, error) {
	if !d.current(p) {
		return Run{}, agent.ErrDenied
	}
	var one int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id=? AND tenant=? AND actor<>?", id, p.owner.Tenant, p.owner.Actor).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	r, err := s.load(ctx, tx, id)
	if err != nil {
		return Run{}, err
	}
	if !d.approve[p.owner][Resource{Skill: r.Task.Input.Skill, Ref: r.Task.Input.Ref}] ||
		!r.permitted(d) {
		return Run{}, ErrNotFound
	}
	if r.Action == nil {
		if r.Next.Status != agent.Approval {
			return Run{}, ErrConflict
		}
		if r.SourceChanged || r.flow != nil && r.flow.mode != "active" {
			return Run{}, ErrConflict
		}
		if err := s.checkParents(ctx, tx, r); err != nil {
			if errors.Is(err, agent.ErrChanged) {
				return Run{}, ErrConflict
			}
			return Run{}, err
		}
	}
	if _, err = readTrace(ctx, tx, r); err != nil {
		return Run{}, err
	}
	return r, nil
}

func (s *Service) Proposal(ctx context.Context, p Principal, id string) (Proposal, error) {
	var offer Proposal
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.reviewable(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		if s.now().UnixMilli() >= r.Deadline {
			return ErrConflict
		}
		offer, err = proposal(r)
		return err
	})
	if err != nil {
		return Proposal{}, err
	}
	return offer, nil
}

// Resolve is the single write boundary for this skill. The approval record,
// optional local ticket, new state and event commit atomically. Never put an
// HTTP request to an external ticketing service inside this transaction.
func (s *Service) Resolve(ctx context.Context, p Principal, id string, v Vote) (Receipt, error) {
	if v.Decision != "approve" && v.Decision != "reject" {
		return Receipt{}, agent.ErrInput
	}
	var receipt Receipt
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		r, err := s.reviewable(ctx, tx, d, p, id)
		if err != nil {
			return err
		}
		if r.Action != nil {
			if r.Action.Reviewer != p.owner.Actor || v != r.Action.Vote {
				return ErrConflict
			}
			receipt = *r.Action
			return nil
		}
		offer, err := proposal(r)
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		if now >= offer.Expires || v.Version != offer.Version || v.Digest != offer.Digest {
			return ErrConflict
		}
		receipt = Receipt{Vote: v, Reviewer: p.owner.Actor, At: now}
		_, err = tx.ExecContext(ctx, "INSERT INTO approvals(run_id,reviewer,decision,version,digest,at_ms) VALUES(?,?,?,?,?,?)",
			id, receipt.Reviewer, v.Decision, v.Version, v.Digest, now)
		if err != nil {
			return err
		}
		if v.Decision == "approve" {
			receipt.Ticket = uuid.NewV4().String()
			_, err = tx.ExecContext(ctx, `INSERT INTO tickets(id,run_id,tenant,ref,window,summary) VALUES(?,?,?,?,?,?)`,
				receipt.Ticket, id, p.owner.Tenant, offer.Ref, offer.Window, offer.Summary)
			if err != nil {
				return err
			}
		}
		r.record(receipt)
		return s.commit(ctx, tx, &r, "approval.decided")
	})
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func (r *Run) record(v Receipt) {
	r.Action = &v
	if v.Decision == "approve" {
		r.stop = "approved"
		r.Next = agent.Decision{Status: agent.Done, Reason: "ticket_created", Answer: "已创建本地排查工单，故障原因仍需核查。"}
	} else {
		r.stop = "rejected"
		r.Next = agent.Decision{Status: agent.Review, Reason: "ticket_rejected", Answer: "审批人拒绝了建单申请。"}
	}
}

// loadReceipt checks the exact effect on every subsequent read. A missing
// ticket, a changed summary or a mismatched actor cannot produce success.
func loadReceipt(ctx context.Context, tx *sql.Tx, r *Run) error {
	var v Receipt
	var tenant, ref, window, summary string
	err := tx.QueryRowContext(ctx, `SELECT a.reviewer,a.decision,a.version,a.digest,a.at_ms,
  coalesce(t.id,''),coalesce(t.tenant,''),coalesce(t.ref,''),coalesce(t.window,''),coalesce(t.summary,'')
  FROM approvals a LEFT JOIN tickets t ON a.run_id=t.run_id WHERE a.run_id=?`, r.Task.ID).
		Scan(&v.Reviewer, &v.Decision, &v.Version, &v.Digest, &v.At, &v.Ticket, &tenant, &ref, &window, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCorrupt
	}
	if err != nil {
		return err
	}
	prior := *r
	prior.Version--
	offer, err := proposal(prior)
	if err != nil || v.Version != offer.Version || v.Digest != offer.Digest || v.Reviewer == "" || v.Reviewer == r.Task.Owner.Actor ||
		v.At >= r.Deadline || v.At < r.Created {
		return ErrCorrupt
	}
	if v.Decision == "approve" {
		if r.stop != "approved" || v.Ticket == "" || tenant != r.Task.Owner.Tenant || ref != offer.Ref || window != offer.Window || summary != offer.Summary {
			return ErrCorrupt
		}
	} else if v.Decision != "reject" || r.stop != "rejected" || v.Ticket != "" {
		return ErrCorrupt
	}
	r.record(v)
	return nil
}
