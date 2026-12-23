package agent

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Registry is immutable after construction. Startup fails on missing tools,
// duplicate permissions and conflicting names instead of silently replacing one.
type Registry struct {
	tools  map[string]Tool
	skills map[string]Skill
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

// ValidName is used for program-defined roles and tool names.
func ValidName(s string) bool { return namePattern.MatchString(s) }

func NewRegistry(tools []Tool, skills []Skill) (*Registry, error) {
	r := &Registry{tools: make(map[string]Tool), skills: make(map[string]Skill)}
	for _, t := range tools {
		if !ValidName(t.Name) || t.Read == nil || t.Validate == nil || strings.TrimSpace(t.Description) == "" {
			return nil, ErrPolicy
		}
		if _, ok := r.tools[t.Name]; ok {
			return nil, ErrPolicy
		}
		r.tools[t.Name] = t
	}
	for _, s := range skills {
		if !ValidName(s.Name) || s.Edition == "" || s.Validate == nil || s.Decide == nil || len(s.Tools) == 0 {
			return nil, ErrPolicy
		}
		if _, ok := r.skills[s.Name]; ok {
			return nil, ErrPolicy
		}
		for i, n := range s.Tools {
			if _, ok := r.tools[n]; !ok || slices.Contains(s.Tools[:i], n) {
				return nil, ErrPolicy
			}
		}
		for role, member := range s.Agents {
			if !ValidName(role) || !member.valid() {
				return nil, ErrPolicy
			}
		}
		s.Agents = maps.Clone(s.Agents)
		s.Tools = slices.Clone(s.Tools)
		r.skills[s.Name] = s
	}
	return r, nil
}

func (r *Registry) Skills() []string { return slices.Sorted(maps.Keys(r.skills)) }

// DataMode exposes only the operator-facing source label.
func (r *Registry) DataMode(name string) string { return r.skills[name].DataMode }

// Start binds a fresh task to the current skill edition. The host owns id.
func (r *Registry) Start(id string, o Owner, in Input) (Task, error) {
	s, ok := r.skills[in.Skill]
	if !ok || id == "" || o.Tenant == "" || o.Actor == "" || strings.TrimSpace(in.Ref) == "" || len(in.Ref) > 128 || len(in.Question) > 2048 || len(in.Thread) > 96 || len(in.Window) > 128 {
		return Task{}, ErrInput
	}
	if err := s.Validate(in); err != nil {
		return Task{}, ErrInput
	}
	if in.Reported != nil {
		in.Reported = new(*in.Reported)
	}
	t := Task{ID: id, Owner: o, Input: in, Edition: s.Edition, DataMode: s.DataMode}
	if s.Snapshot != nil {
		t.Snapshot = s.Snapshot(o, in)
	}
	return t, nil
}

// Current prevents a new read or effect across snapshot revisions. Replay
// deliberately remains available for a historical, authorized observation.
func (r *Registry) Current(t Task) bool {
	s, ok := r.skills[t.Input.Skill]
	if !ok || t.Edition != s.Edition || t.DataMode != "" && s.DataMode != t.DataMode {
		return false
	}
	if s.Snapshot == nil {
		return t.Snapshot == ""
	}
	return t.Snapshot == s.Snapshot(t.Owner, t.Input)
}

func query(t Task, d Decision, tool string) Query {
	if t.Input.Reported != nil {
		t.Input.Reported = new(*t.Input.Reported)
	}
	return Query{RunID: t.ID, Snapshot: t.Snapshot, Owner: t.Owner, Input: t.Input, Tool: tool, Role: d.Role}
}

// check enforces envelope invariants before running the domain validator.
func (r *Registry) check(q Query, f Fact) error {
	if f.Tenant != q.Owner.Tenant || f.Ref != q.Input.Ref || f.Window != q.Input.Window || f.Tool != q.Tool || f.Source == "" || len(f.Source) > 256 || !utf8.ValidString(f.Source) || len(f.Values) > 32 {
		return ErrEvidence
	}
	for k, v := range f.Values {
		if !ValidName(k) || len(v) > 4096 || !utf8.ValidString(v) {
			return ErrEvidence
		}
	}
	tool, ok := r.tools[f.Tool]
	if !ok || tool.Validate(q, f) != nil {
		return ErrEvidence
	}
	return nil
}

// Replay recomputes the legal options at every prefix. Checking only the last
// result would allow reordered, duplicated or cross-resource observations.
func (r *Registry) Replay(t Task) (Decision, error) {
	fresh, err := r.Start(t.ID, t.Owner, t.Input)
	if err != nil || fresh.Edition != t.Edition || len(t.Steps) > MaxSteps {
		return Decision{}, ErrEvidence
	}
	s := r.skills[t.Input.Skill]
	for i := 0; i <= len(t.Steps); i++ {
		d := s.Decide(t.Input, t.Steps[:i:i])
		switch d.Status {
		case Ready:
			if !s.withinBudget(d.Role, t.Steps[:i]) || i >= MaxSteps || !ValidName(d.Role) || len(d.Options) == 0 || d.Answer != "" {
				return Decision{}, ErrPolicy
			}
			for j, n := range d.Options {
				if !slices.Contains(s.Tools, n) || slices.Contains(d.Options[:j], n) {
					return Decision{}, ErrPolicy
				}
				for _, prev := range t.Steps[:i] {
					if prev.Fact.Tool == n {
						return Decision{}, ErrPolicy
					}
				}
			}
		case Waiting, Review, Done, Approval:
			if len(d.Options) > 0 || d.Reason == "" || (d.Status == Done && len(t.Steps[:i]) == 0) {
				return Decision{}, ErrPolicy
			}
		default:
			return Decision{}, ErrPolicy
		}
		if i == len(t.Steps) {
			return d, nil
		}
		step := t.Steps[i]
		if d.Status != Ready || step.Role != d.Role || step.Millis < 0 || !slices.Contains(d.Options, step.Fact.Tool) || !slices.Contains([]string{"rule", "forced", "model", "fallback"}, step.By) {
			return Decision{}, ErrEvidence
		}
		if (len(d.Options) == 1) != (step.By == "forced") || ((step.By == "rule" || step.By == "fallback") && step.Fact.Tool != d.Options[0]) {
			return Decision{}, ErrEvidence
		}
		if err := r.check(query(t, d, step.Fact.Tool), step.Fact); err != nil {
			return Decision{}, err
		}
	}
	panic("unreachable")
}
