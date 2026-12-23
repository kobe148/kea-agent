package skills

import (
	"embed"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/kobe148/kea-agent/agent"
)

//go:embed policies/*.json
var policies embed.FS

// Manifest is a local, versioned capability declaration. It binds compiled
// functions to roles. It cannot introduce a new executable or network target.
type Manifest struct {
	Title       string              `json:"title,omitempty"`
	Name        string              `json:"name"`
	Edition     string              `json:"edition"`
	Description string              `json:"description"`
	Roles       map[string][]string `json:"roles"`
}

// Bind rejects policy drift at startup and checks each decision on replay.
// A role may receive only a subset of the exact tools compiled into the skill.
func Bind(b Bundle, data []byte) (Bundle, error) {
	var m Manifest
	if json.Unmarshal(data, &m, json.RejectUnknownMembers(true)) != nil ||
		m.Name != b.Skill.Name || m.Edition != b.Skill.Edition || strings.TrimSpace(m.Description) == "" ||
		b.Skill.Decide == nil || len(m.Roles) == 0 {
		return Bundle{}, agent.ErrPolicy
	}
	used := make(map[string]bool)
	for role, names := range m.Roles {
		if !agent.ValidName(role) || len(names) == 0 {
			return Bundle{}, agent.ErrPolicy
		}
		for i, n := range names {
			if !slices.Contains(b.Skill.Tools, n) || slices.Contains(names[:i], n) {
				return Bundle{}, agent.ErrPolicy
			}
			used[n] = true
		}
	}
	for _, n := range b.Skill.Tools {
		if !used[n] {
			return Bundle{}, agent.ErrPolicy
		}
	}
	decide := b.Skill.Decide
	b.Skill.Decide = func(in agent.Input, steps []agent.Step) agent.Decision {
		d := decide(in, steps)
		if d.Status == agent.Ready {
			for _, name := range d.Options {
				if !slices.Contains(m.Roles[d.Role], name) {
					return agent.Decision{}
				}
			}
		}
		return d
	}
	return b, nil
}

// Catalog is the service composition root. Each built-in bundle must have
// a matching reviewed manifest. Source IDs pin live adapters across restarts
// so a resumed task cannot silently switch to another observation backend.
func Catalog(sources map[string]string, bundles ...Bundle) (*agent.Registry, error) {
	bound := make([]Bundle, 0, len(bundles))
	for _, b := range bundles {
		if !agent.ValidName(b.Skill.Name) {
			return nil, agent.ErrPolicy
		}
		raw, err := policies.ReadFile("policies/" + b.Skill.Name + ".json")
		if err != nil {
			return nil, agent.ErrPolicy
		}
		item, err := Bind(b, raw)
		if err != nil {
			return nil, err
		}
		if id := sources[item.Skill.Name]; id != "" {
			item.Skill.Edition += "@" + id
		}
		bound = append(bound, item)
	}
	return Registry(bound...)
}
