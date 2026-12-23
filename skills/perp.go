package skills

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/perp"
)

// The manifest and the stage order are checked independently. All decisions
// here are forced: a language model cannot skip the reconciliation gates,
// choose a different account or approve a trade.
var perpPaths = map[string][]string{
	"perp_quality":   {"cut"},
	"perp_latency":   {"trace"},
	"perp_reconcile": {"cut", "state", "ledger", "views"},
	"perp_position":  {"cut", "state", "ledger", "position"},
	"perp_trader":    {"cut", "state", "ledger", "attribution"},
	"perp_risk":      {"cut", "state", "ledger", "risk"},
}

type perpKey struct{ tenant, ref, window string }

type perpRecord struct {
	snapshot string
	facts    map[string]agent.Fact
}

// Perpetuals binds only prevalidated, bounded case exports. The CLI and the
// persistent service use the same manifests, next-step logic and receipts.
func Perpetuals(cases []perp.Case) ([]Bundle, error) {
	var out []Bundle
	for _, name := range slices.Sorted(maps.Keys(perpPaths)) {
		records := make(map[perpKey]perpRecord)
		for _, item := range cases {
			key := perpKey{item.Tenant, item.Ref, item.Window}
			if _, dup := records[key]; dup {
				return nil, agent.ErrPolicy
			}
			report := item.Reports[name]
			rec, err := pinReport(item, name, report)
			if err != nil {
				return nil, err
			}
			records[key] = rec
		}
		out = append(out, perpSkill(name, records))
	}
	return out, nil
}

// pinReport commits to the exact file digest and each authorized stage. A
// corrected file prevents new steps on the old snapshot. Completed receipts
// can still be verified offline without retaining the full financial export.
// As with the event journal, this is a consistency check, not a signature.
func pinReport(item perp.Case, name string, report []perp.Check) (perpRecord, error) {
	path := perpPaths[name]
	if len(report) == 0 || len(report) > len(path) || len(item.Digest) != 64 {
		return perpRecord{}, agent.ErrPolicy
	}
	rec := perpRecord{facts: make(map[string]agent.Fact)}
	var proofs []string
	for i, step := range report {
		last := i == len(report)-1
		if step.Stage != path[i] || !agent.ValidName(step.Code) || step.Text == "" ||
			step.Review && !last || last && !step.Review && len(report) != len(path) && !(name == "perp_reconcile" && step.Stage == "ledger") {
			return perpRecord{}, agent.ErrPolicy
		}
		v := maps.Clone(step.Values)
		if v == nil {
			v = make(map[string]string)
		}
		v["code"], v["explanation"], v["input_digest"] = step.Code, step.Text, item.Digest
		v["status"] = string(agent.Ready)
		if step.Review {
			v["status"] = string(agent.Review)
		} else if last {
			v["status"] = string(agent.Done)
		}
		tool := name + "_" + step.Stage
		f := agent.Fact{Tenant: item.Tenant, Ref: item.Ref, Window: item.Window, Tool: tool, Source: "perp/" + step.Stage + "-v1", Values: v}
		rec.facts[tool] = f
		proofs = append(proofs, snapshotID(f))
	}
	rec.snapshot = strings.Join(proofs, ".")
	return rec, nil
}

func perpSkill(name string, records map[perpKey]perpRecord) Bundle {
	lookup := func(o agent.Owner, in agent.Input) perpRecord {
		return records[perpKey{o.Tenant, in.Ref, in.Window}]
	}
	s := agent.Skill{Name: name, Edition: "1", Snapshot: func(o agent.Owner, in agent.Input) string {
		return lookup(o, in).snapshot
	}, Validate: func(in agent.Input) error {
		t, err := time.Parse(time.RFC3339Nano, in.Window)
		if err != nil || t.UTC().Format(time.RFC3339Nano) != in.Window || in.Reported != nil || in.ReuseWindow || in.Question != "" {
			return agent.ErrInput
		}
		return nil
	}}
	var tools []agent.Tool
	for i, stage := range perpPaths[name] {
		tool := name + "_" + stage
		s.Tools = append(s.Tools, tool)
		tools = append(tools, agent.Tool{Name: tool, Description: "Read a scoped " + stage + " receipt from the pinned export.",
			Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
				if err := ctx.Err(); err != nil {
					return agent.Fact{}, err
				}
				rec := lookup(q.Owner, q.Input)
				f, ok := rec.facts[tool]
				if !ok {
					return agent.Fact{}, agent.ErrUnavailable
				}
				if rec.snapshot != q.Snapshot {
					return agent.Fact{}, agent.ErrChanged
				}
				// The engine clones the values before committing. Keep even
				// direct Tool callers from mutating a subsequent read.
				f.Values = maps.Clone(f.Values)
				return f, nil
			},
			Validate: func(q agent.Query, f agent.Fact) error {
				proofs := strings.Split(q.Snapshot, ".")
				if i >= len(proofs) || len(proofs[i]) != 64 || proofs[i] != snapshotID(f) {
					return agent.ErrEvidence
				}
				return nil
			},
		})
	}
	order := slices.Clone(s.Tools)
	s.Decide = func(_ agent.Input, steps []agent.Step) agent.Decision {
		if len(steps) > 0 {
			v := steps[len(steps)-1].Fact.Values
			switch status := agent.Status(v["status"]); status {
			case agent.Done, agent.Review:
				return agent.Decision{Status: status, Reason: v["code"], Answer: v["explanation"]}
			case agent.Ready:
			default:
				return agent.Decision{}
			}
		}
		if len(steps) >= len(order) {
			return agent.Decision{}
		}
		return agent.Decision{Status: agent.Ready, Role: "auditor", Options: []string{order[len(steps)]}}
	}
	return Bundle{Skill: s, Tools: tools}
}
