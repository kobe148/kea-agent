package control

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/kobe148/kea-agent/agent"
)

// Session reveals only this actor's current grants. The UI uses data mode to
// label live connections before submission. The server still enforces the
// actual resource grant and source binding on every subsequent operation.
type Session struct {
	Owner      agent.Owner `json:"owner"`
	Read       []Grant     `json:"read"`
	CanApprove bool        `json:"can_approve"`
	Planner    bool        `json:"planner_configured"`
}
type Grant struct {
	Resource
	Mode string `json:"data_mode"`
}

func (s *Service) Session(p Principal) (Session, error) {
	s.access.mu.RLock()
	defer s.access.mu.RUnlock()
	d := s.access.data
	if !d.current(p) {
		return Session{}, agent.ErrDenied
	}
	result := Session{Owner: p.owner, CanApprove: len(d.approve[p.owner]) > 0, Planner: s.engine.Provider != nil}
	for r := range d.read[p.owner] {
		result.Read = append(result.Read, Grant{Resource: r, Mode: s.engine.Registry.DataMode(r.Skill)})
	}
	slices.SortFunc(result.Read, func(a, b Grant) int {
		return cmp.Or(cmp.Compare(a.Skill, b.Skill), cmp.Compare(a.Ref, b.Ref))
	})
	return result, nil
}

type RunIndex struct {
	ID      string       `json:"id"`
	Skill   string       `json:"skill"`
	Ref     string       `json:"ref"`
	Status  agent.Status `json:"status"`
	Created int64        `json:"created_ms"`
}

// Runs returns standalone tasks. Graph members already have their own
// index and never displace standalone jobs in this list.
func (s *Service) Runs(ctx context.Context, p Principal) ([]RunIndex, error) {
	var result []RunIndex
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.current(p) {
			return agent.ErrDenied
		}
		ids, err := recent(ctx, tx, `SELECT id FROM runs r WHERE tenant=? AND actor=? AND status<>'corrupt'
            AND NOT EXISTS(SELECT 1 FROM workflow_tasks WHERE run_id=r.id) ORDER BY created_ms DESC,rowid DESC LIMIT 30`,
			p.owner.Tenant, p.owner.Actor)
		if err != nil {
			return err
		}
		for _, id := range ids {
			r, err := s.owned(ctx, tx, d, p, id)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCorrupt) {
				continue
			}
			if err != nil {
				return err
			}
			if _, err := readTrace(ctx, tx, r); err != nil {
				if errors.Is(err, ErrCorrupt) {
					continue
				}
				return err
			}
			result = append(result, RunIndex{ID: id, Skill: r.Task.Input.Skill, Ref: r.Task.Input.Ref, Status: r.Next.Status, Created: r.Created})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Offers uses the exact same checks as reading a proposal by ID. No task
// details or unrelated resources are disclosed to a reviewer. Paused,
// expired, superseded and self-owned proposals cannot be voted through.
func (s *Service) Offers(ctx context.Context, p Principal) ([]Proposal, error) {
	var offers []Proposal
	err := s.inTx(ctx, func(tx *sql.Tx, d directory) error {
		if !d.current(p) {
			return agent.ErrDenied
		}
		if len(d.approve[p.owner]) == 0 {
			return nil
		}
		now := s.now().UnixMilli()
		ids, err := recent(ctx, tx, `SELECT id FROM runs WHERE tenant=? AND actor<>? AND status='approval'
            AND deadline_ms>? ORDER BY deadline_ms,rowid LIMIT 128`, p.owner.Tenant, p.owner.Actor, now)
		if err != nil {
			return err
		}
		for _, id := range ids {
			r, err := s.reviewable(ctx, tx, d, p, id)
			if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrCorrupt) {
				continue
			}
			if err != nil {
				return err
			}
			offer, err := proposal(r)
			if err != nil {
				return err
			}
			offers = append(offers, offer)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return offers, nil
}
