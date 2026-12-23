// Package orchestration defines the bounded, deterministic part of the
// coordinator. It never starts goroutines, acquires leases or calls a model.
package orchestration

import (
	"slices"

	"github.com/kobe148/kea-agent/agent"
)

// Small graphs bound both the transaction that admits a workflow and the
// worst case fan-out after one task fails. Workers still obey tenant limits.
const MaxTasks = 16

type Spec struct {
	Tasks []Task `json:"tasks"`
}

type Task struct {
	Name  string      `json:"name"`
	Needs []string    `json:"needs,omitempty"`
	Input agent.Input `json:"input"`
}

// Order returns a stable topological order, preserving submission order when
// several tasks are eligible together. Reject ambiguous edges and cycles before
// writing any rows. Graph nodes have private checkpoints, never shared threads.
func (s Spec) Order() ([]Task, error) {
	if len(s.Tasks) == 0 || len(s.Tasks) > MaxTasks {
		return nil, agent.ErrInput
	}
	known := make(map[string]bool, len(s.Tasks))
	for _, t := range s.Tasks {
		if !agent.ValidName(t.Name) || known[t.Name] || len(t.Needs) >= len(s.Tasks) ||
			t.Input.Thread != "" || t.Input.ReuseWindow {
			return nil, agent.ErrInput
		}
		known[t.Name] = true
	}
	for _, t := range s.Tasks {
		for i, n := range t.Needs {
			if !known[n] || n == t.Name || slices.Contains(t.Needs[:i], n) {
				return nil, agent.ErrInput
			}
		}
	}
	seen := make(map[string]bool, len(s.Tasks))
	result := make([]Task, 0, len(s.Tasks))
	for len(result) < len(s.Tasks) {
		count := len(result)
		for _, t := range s.Tasks {
			if seen[t.Name] || slices.ContainsFunc(t.Needs, func(n string) bool { return !seen[n] }) {
				continue
			}
			seen[t.Name] = true
			result = append(result, t)
		}
		if len(result) == count {
			return nil, agent.ErrInput
		}
	}
	return result, nil
}

// Blocked is a scheduling state. Only the coordinator can release a child.
// A successful check may itself find a business discrepancy. The skill must
// return review when that finding should prevent dependent work.
const Blocked agent.Status = "blocked"

func Pending(status agent.Status) bool {
	switch status {
	case agent.Ready, agent.Waiting, agent.Approval, Blocked:
		return true
	}
	return false
}

// Gate inspects all direct parents. One terminal failure is enough to stop
// this branch, even when a different parent still awaits a decision.
func Gate(needs []string, states map[string]agent.Status) agent.Status {
	result := agent.Ready
	for _, n := range needs {
		switch s := states[n]; {
		case s == agent.Done:
		case Pending(s):
			result = Blocked
		default:
			return agent.Review
		}
	}
	return result
}
