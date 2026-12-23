package control

import (
	"context"
	"encoding/json/v2"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/internal/executor"
	"github.com/kobe148/kea-agent/internal/orchestration"
)

// Trigger binds one caller and one kind of delivery to a reviewed graph.
// The delivery can never supply a graph, business inputs or an identity.
// An empty startup configuration disables the entire surface.
type Trigger struct {
	Name         string             `json:"name"`
	Owner        agent.Owner        `json:"owner"`
	Kind         string             `json:"kind"`
	EveryMinutes int                `json:"every_minutes,omitzero"`
	Workflow     orchestration.Spec `json:"workflow"`
}

type triggerKey struct {
	owner agent.Owner
	name  string
}

// Delivery is the only accepted request shape. External adapters must verify
// their source before translating a webhook to a non-sensitive event ID.
type Delivery struct {
	EventID      string `json:"event_id,omitempty"`
	ScheduledFor string `json:"scheduled_for,omitempty"`
}

// Origin is embedded in the checksummed workflow manifest. It is useful for
// audit without retaining a raw upstream ID, message, or authorization token.
type Origin struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Slot         string `json:"slot_utc,omitempty"`
	EveryMinutes int    `json:"every_minutes,omitzero"`
}

func compileTriggers(reg *agent.Registry, rules []Trigger) (map[triggerKey]Trigger, error) {
	if len(rules) > 64 {
		return nil, agent.ErrPolicy
	}
	out := make(map[triggerKey]Trigger, len(rules))
	for _, rule := range rules {
		key := triggerKey{rule.Owner, rule.Name}
		if !agent.ValidName(rule.Name) || !identifier.MatchString(rule.Owner.Tenant) || !identifier.MatchString(rule.Owner.Actor) ||
			out[key].Name != "" {
			return nil, agent.ErrPolicy
		}
		switch rule.Kind {
		case "event":
			if rule.EveryMinutes != 0 {
				return nil, agent.ErrPolicy
			}
		case "interval":
			if rule.EveryMinutes < 1 || rule.EveryMinutes > 1440 {
				return nil, agent.ErrPolicy
			}
		default:
			return nil, agent.ErrPolicy
		}
		// Deep copy even the nested needs and amount pointers. A caller cannot
		// change a running service's rules by editing its original Go slice.
		raw, err := encode(rule.Workflow)
		if err != nil || len(raw) > 16<<10 {
			return nil, agent.ErrPolicy
		}
		rule.Workflow = orchestration.Spec{}
		if json.Unmarshal(raw, &rule.Workflow, json.RejectUnknownMembers(true)) != nil {
			return nil, agent.ErrPolicy
		}
		tasks, err := rule.Workflow.Order()
		if err != nil {
			return nil, agent.ErrPolicy
		}
		for _, node := range tasks {
			if node.Input.Skill == browser.Skill || node.Input.Skill == executor.Skill {
				return nil, agent.ErrPolicy
			}
			task, err := reg.Start("validate", rule.Owner, node.Input)
			if err != nil {
				return nil, agent.ErrPolicy
			}
			first, err := reg.Replay(task)
			if err != nil || first.Status != agent.Ready {
				return nil, agent.ErrPolicy
			}
		}
		out[key] = rule
	}
	return out, nil
}

// Deliver admits a graph once per actor, trigger and event (or UTC slot).
// There is no timer loop. A trusted scheduler sends the original timestamp
// on each delivery, so retrying after a slot boundary cannot start new work.
func (s *Service) Deliver(ctx context.Context, p Principal, name string, in Delivery) (Workflow, bool, error) {
	rule, ok := s.triggers[triggerKey{p.owner, name}]
	if !ok {
		return Workflow{}, false, ErrNotFound
	}
	source := &Origin{Name: name, Kind: rule.Kind, EveryMinutes: rule.EveryMinutes}
	key := "trigger/" + name + "/" + rule.Kind + "/"
	var expires time.Time
	if rule.Kind == "event" {
		if !identifier.MatchString(in.EventID) || in.ScheduledFor != "" {
			return Workflow{}, false, agent.ErrInput
		}
		key += digest([]byte(in.EventID))
	} else {
		at, err := time.Parse(time.RFC3339, in.ScheduledFor)
		if err != nil || at.UTC().Format(time.RFC3339) != in.ScheduledFor || in.EventID != "" || at.Unix() < 0 {
			return Workflow{}, false, agent.ErrInput
		}
		if at.After(s.now()) {
			return Workflow{}, false, ErrConflict
		}
		seconds := int64(rule.EveryMinutes) * 60
		slot := time.Unix(at.Unix()/seconds*seconds, 0).UTC()
		expires = slot.Add(time.Duration(rule.EveryMinutes) * time.Minute)
		source.Slot = slot.Format(time.RFC3339)
		key += source.Slot
	}
	return s.submitGraph(ctx, p, key, rule.Workflow, source, expires)
}
