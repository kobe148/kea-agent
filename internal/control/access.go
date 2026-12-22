// Package control owns authentication, durable task state and worker leases.
// Each mutation checks authorization inside the same short transaction that
// reads the current task. No external I/O runs under that transaction.
package control

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"sync"

	"github.com/kobe148/kea-agent/agent"
)

// Resource grants one skill on one exact object. There is no wildcard mode.
type Resource struct {
	Skill string `json:"skill"`
	Ref   string `json:"ref"`
}

// Account contains the digest of a high-entropy bearer token. This mechanism
// is intended for a single-service pilot, not for storing human passwords.
type Account struct {
	Owner     agent.Owner `json:"owner"`
	TokenHash string      `json:"token_sha256"`
	Read      []Resource  `json:"read"`
	Approve   []Resource  `json:"approve,omitempty"`
}

// Principal is opaque outside this package. A token rotation invalidates old
// interactive sessions, even when the actor retains the same resource grants.
type Principal struct {
	owner agent.Owner
	hash  string
}

type directory struct {
	approve map[agent.Owner]map[Resource]bool
	tokens  map[string]agent.Owner
	read    map[agent.Owner]map[Resource]bool
}

type Access struct {
	mu   sync.RWMutex
	data directory
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Replace validates the entire new directory before an atomic swap. Empty
// input revokes everyone. Invalid input leaves the previous grants intact.
func (a *Access) Replace(accounts []Account) error {
	d := directory{approve: make(map[agent.Owner]map[Resource]bool), tokens: make(map[string]agent.Owner), read: make(map[agent.Owner]map[Resource]bool)}
	for _, acc := range accounts {
		o := acc.Owner
		digest, err := hex.DecodeString(acc.TokenHash)
		if err != nil || len(digest) != sha256.Size || strings.ToLower(acc.TokenHash) != acc.TokenHash ||
			!identifier.MatchString(o.Tenant) || !identifier.MatchString(o.Actor) || d.read[o] != nil {
			return agent.ErrPolicy
		}
		if _, exists := d.tokens[acc.TokenHash]; exists {
			return agent.ErrPolicy
		}
		d.tokens[acc.TokenHash] = o
		d.read[o] = make(map[Resource]bool)
		d.approve[o] = make(map[Resource]bool)
		for _, r := range acc.Approve {
			if r.Skill != "incident" || !identifier.MatchString(r.Ref) || d.approve[o][r] {
				return agent.ErrPolicy
			}
			d.approve[o][r] = true
		}
		for _, r := range acc.Read {
			if !agent.ValidName(r.Skill) || !identifier.MatchString(r.Ref) || d.read[o][r] {
				return agent.ErrPolicy
			}
			d.read[o][r] = true
		}
	}
	a.mu.Lock()
	a.data = d
	a.mu.Unlock()
	return nil
}

func (a *Access) Authenticate(token string) (Principal, error) {
	if len(token) < 24 || len(token) > 512 {
		return Principal{}, agent.ErrDenied
	}
	hash := TokenHash(token)
	a.mu.RLock()
	defer a.mu.RUnlock()
	o, ok := a.data.tokens[hash]
	if !ok {
		return Principal{}, agent.ErrDenied
	}
	return Principal{owner: o, hash: hash}, nil
}

func (d directory) permits(o agent.Owner, in agent.Input) bool {
	return d.read[o][Resource{Skill: in.Skill, Ref: in.Ref}]
}

func (d directory) current(p Principal) bool {
	o, ok := d.tokens[p.hash]
	return ok && o == p.owner
}
