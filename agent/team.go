package agent

import "strings"

// Specialist is one agent in a supervisor-led workflow. The supervisor
// (Skill.Decide) owns transitions. Each specialist may have its own model
// provider, planning instructions and read limit. The manifest independently
// restricts which tools can be delegated to each role.
type Specialist struct {
	Brief    string
	MaxReads int
	Provider Provider
}

func (m Specialist) valid() bool {
	return m.MaxReads > 0 && m.MaxReads <= MaxSteps && strings.TrimSpace(m.Brief) != "" && len(m.Brief) <= 256
}

func (s Skill) withinBudget(role string, steps []Step) bool {
	if len(s.Agents) == 0 {
		return true
	}
	remaining := s.Agents[role].MaxReads
	for _, step := range steps {
		if step.Role == role {
			remaining--
		}
	}
	return remaining > 0
}

func (e Engine) planner(t Task, d Decision) Provider {
	if e.Registry != nil {
		if p := e.Registry.skills[t.Input.Skill].Agents[d.Role].Provider; p != nil {
			return p
		}
	}
	return e.Provider
}

// NeedsModel lets the durable host reserve the correct amount before invoking
// a specialist, including a specialist with its own provider.
func (e Engine) NeedsModel(t Task, d Decision) bool {
	return len(d.Options) > 1 && e.planner(t, d) != nil
}

// delegate gives a specialist only its own history, never a peer's receipts
// or dialogue. A handoff consists of a trusted supervisor hint and the name
// of the previous role. All evidence remains in the durable parent task.
func (e Engine) delegate(t Task, d Decision) (Task, Decision, string) {
	specialist, ok := e.Registry.skills[t.Input.Skill].Agents[d.Role]
	if !ok {
		return t, d, ""
	}
	var parent string
	if n := len(t.Steps); n > 0 && t.Steps[n-1].Role != d.Role {
		parent = t.Steps[n-1].Role
	}
	var own []Step
	for _, s := range t.Steps {
		if s.Role == d.Role {
			own = append(own, s)
		}
	}
	t.Steps = own
	t.Memory = nil
	d.Hint = strings.TrimSpace(specialist.Brief + " " + d.Hint)
	if parent != "" {
		d.Hint += " Handoff from " + parent + "."
	}
	return t, d, parent
}
