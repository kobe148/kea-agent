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

// DeliveryGrant authenticates an external adapter for one named template.
// The account's interactive credentials and approval privileges stay private.
type DeliveryGrant struct {
	Trigger   string `json:"trigger"`
	TokenHash string `json:"token_sha256"`
}

// Account contains the digest of a high-entropy bearer token. This mechanism
// is intended for a single-service pilot, not for storing human passwords.
type Account struct {
	Owner     agent.Owner     `json:"owner"`
	TokenHash string          `json:"token_sha256"`
	Read      []Resource      `json:"read"`
	Approve   []Resource      `json:"approve,omitempty"`
	Delivery  []DeliveryGrant `json:"delivery_tokens,omitempty"`
}

// Principal is opaque outside this package. A token rotation invalidates old
// interactive sessions, even when the actor retains the same resource grants.
type Principal struct {
	owner   agent.Owner
	hash    string
	trigger string // nonempty only for a one-template adapter
}

type directory struct {
	approve  map[agent.Owner]map[Resource]bool
	tokens   map[string]agent.Owner
	delivery map[string]triggerKey
	read     map[agent.Owner]map[Resource]bool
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

// Each digest must have exactly one purpose and one owner across all
// accounts. This is checked even if a delivery grant precedes a colliding
// interactive token in the configuration.
func (d directory) availableHash(hash string) bool {
	if len(hash) != 2*sha256.Size || strings.ToLower(hash) != hash {
		return false
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return false
	}
	_, interactive := d.tokens[hash]
	_, adapter := d.delivery[hash]
	return !interactive && !adapter
}

// Replace validates the entire new directory before an atomic swap. Empty
// input revokes everyone. Invalid input leaves the previous grants intact.
func (a *Access) Replace(accounts []Account) error {
	d := directory{
		approve:  make(map[agent.Owner]map[Resource]bool),
		tokens:   make(map[string]agent.Owner),
		delivery: make(map[string]triggerKey),
		read:     make(map[agent.Owner]map[Resource]bool),
	}
	for _, acc := range accounts {
		o := acc.Owner
		if !d.availableHash(acc.TokenHash) || !identifier.MatchString(o.Tenant) ||
			!identifier.MatchString(o.Actor) || d.read[o] != nil || len(acc.Delivery) > 64 {
			return agent.ErrPolicy
		}
		d.tokens[acc.TokenHash] = o
		for _, grant := range acc.Delivery {
			if !agent.ValidName(grant.Trigger) || !d.availableHash(grant.TokenHash) {
				return agent.ErrPolicy
			}
			d.delivery[grant.TokenHash] = triggerKey{owner: o, name: grant.Trigger}
		}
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
	return a.authenticate(token, "")
}

// AuthenticateDelivery is restricted to the delivery endpoint. Interactive
// credentials still work here for an operator testing their own template.
func (a *Access) AuthenticateDelivery(token, name string) (Principal, error) {
	if !agent.ValidName(name) {
		return Principal{}, agent.ErrDenied
	}
	return a.authenticate(token, name)
}

func (a *Access) authenticate(token, name string) (Principal, error) {
	if len(token) < 24 || len(token) > 512 {
		return Principal{}, agent.ErrDenied
	}
	hash := TokenHash(token)
	a.mu.RLock()
	defer a.mu.RUnlock()
	if o, ok := a.data.tokens[hash]; ok {
		return Principal{owner: o, hash: hash}, nil
	}
	if key, ok := a.data.delivery[hash]; ok && name != "" && key.name == name {
		return Principal{owner: key.owner, hash: hash, trigger: name}, nil
	}
	return Principal{}, agent.ErrDenied
}

func (d directory) permits(o agent.Owner, in agent.Input) bool {
	return d.read[o][Resource{Skill: in.Skill, Ref: in.Ref}]
}

func (d directory) current(p Principal) bool {
	o, ok := d.tokens[p.hash]
	return p.trigger == "" && ok && o == p.owner
}

// maySubmit runs in the transaction that checks every node's resource
// grants. No prior successful authentication can survive revocation here.
func (d directory) maySubmit(p Principal, source *Origin) bool {
	if p.trigger == "" {
		return d.current(p)
	}
	key, ok := d.delivery[p.hash]
	return ok && source != nil && p.trigger == source.Name && key.name == p.trigger && key.owner == p.owner
}
