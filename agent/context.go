package agent

import (
	"encoding/json/v2"
	"slices"
)

// MaxTurns bounds the number of completed turns considered at submission.
const MaxTurns = 16

// Turn is the only form of cross-run memory visible to the model. Numeric
// observations, scope, free text and identifiers stay in the host checkpoint.
type Turn struct {
	Outcome string   `json:"outcome"`
	Tools   []string `json:"tools"`
}

// BuildPrompt compresses oldest turns into outcome counts until the complete
// JSON fits. If necessary drop even the counts. Current instructions,
// authorized options and active-step history are never truncated. The caller
// must not mistake a byte budget for provider-specific token accounting.
func BuildPrompt(t Task, d Decision, budget int) (Prompt, error) {
	p, _, err := buildPrompt(t, d, budget)
	return p, err
}

// Return the length we already measured. Never retain or log the serialized
// prompt. Only the selected skill, role and legal options enter this object.
func buildPrompt(t Task, d Decision, budget int) (Prompt, int, error) {
	if budget <= 0 {
		budget = 512
	}
	if len(t.Memory) > MaxTurns {
		return Prompt{}, 0, ErrLimit
	}
	p := Prompt{Skill: t.Input.Skill, Role: d.Role, Allowed: slices.Clone(d.Options), Hint: d.Hint}
	for _, s := range t.Steps {
		p.History = append(p.History, s.Fact.Tool)
	}
	for _, m := range t.Memory {
		if !ValidName(m.Outcome) || len(m.Tools) > MaxSteps {
			return Prompt{}, 0, ErrEvidence
		}
		for _, n := range m.Tools {
			if !ValidName(n) {
				return Prompt{}, 0, ErrEvidence
			}
		}
		p.Recent = append(p.Recent, Turn{Outcome: m.Outcome, Tools: slices.Clone(m.Tools)})
	}
	var size int
	fits := func() bool {
		b, err := json.Marshal(p)
		size = len(b)
		return err == nil && size <= budget
	}
	if fits() {
		return p, size, nil
	}
	p.Earlier = make(map[string]int)
	for len(p.Recent) > 0 {
		i := len(p.Recent) - 1
		p.Earlier[p.Recent[i].Outcome]++
		p.Recent = p.Recent[:i:i]
		if fits() {
			return p, size, nil
		}
	}
	p.Earlier = nil
	if !fits() {
		return Prompt{}, 0, ErrLimit
	}
	return p, size, nil
}
