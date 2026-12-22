// Package eval runs labeled cases against a fresh service and independently
// grades the final state, evidence path and selected receipt fields.
package eval

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
)

//go:embed cases.json
var cases []byte

type label struct {
	Name   string            `json:"name"`
	Input  agent.Input       `json:"input"`
	Status agent.Status      `json:"status"`
	Reason string            `json:"reason"`
	Paths  []string          `json:"paths"`
	Check  map[string]string `json:"check,omitempty"`
}

type Result struct {
	Name     string        `json:"name"`
	Status   agent.Status  `json:"status"`
	Reason   string        `json:"reason"`
	Path     string        `json:"path"`
	Failures []string      `json:"failures"`
	Usage    control.Meter `json:"usage"`
}

type Report struct {
	Total   int      `json:"total"`
	Passed  int      `json:"passed"`
	Results []Result `json:"results"`
}

// grade never derives a label from the skill's own decision logic. A correct
// verbal conclusion reached through an illegal or incomplete path still fails.
func grade(want label, r control.Run, tr control.Trace) Result {
	result := Result{Name: want.Name, Status: r.Next.Status, Reason: r.Next.Reason, Usage: tr.Meter}
	var path []string
	receipts := make(map[string]string)
	for _, s := range r.Task.Steps {
		f := s.Fact
		path = append(path, f.Tool)
		receipts[f.Tool+".source"] = f.Source
		for k, v := range f.Values {
			receipts[f.Tool+"."+k] = v
		}
	}
	result.Path = strings.Join(path, "/")
	if result.Status != want.Status {
		result.Failures = append(result.Failures, "status")
	}
	if result.Reason != want.Reason {
		result.Failures = append(result.Failures, "reason")
	}
	if !slices.Contains(want.Paths, result.Path) {
		result.Failures = append(result.Failures, "path")
	}
	if tr.TraceID != r.Task.ID || tr.Decision.Reason != result.Reason || tr.Decision.Status != result.Status {
		result.Failures = append(result.Failures, "replay")
	}
	for key, value := range want.Check {
		if got, ok := receipts[key]; !ok || got != value {
			result.Failures = append(result.Failures, key)
		}
	}
	if want.Input.Skill == "reconcile" && strings.Contains(r.Next.Answer, "重复消费") {
		result.Failures = append(result.Failures, "unsupported_cause")
	}
	slices.Sort(result.Failures)
	return result
}

// Run uses real claim, commit, ACL, replay and SQLite paths. The caller must
// supply a new database and explicitly choose any external provider.
func Run(ctx context.Context, dbPath string, e agent.Engine) (Report, error) {
	var labels []label
	if err := json.Unmarshal(cases, &labels, json.RejectUnknownMembers(true)); err != nil {
		return Report{}, err
	}
	if len(labels) == 0 {
		return Report{}, agent.ErrInput
	}
	token := rand.Text()
	acc := control.Account{Owner: agent.Owner{Tenant: "demo", Actor: "evaluator"}, TokenHash: control.TokenHash(token)}
	seen := make(map[string]bool)
	for _, tc := range labels {
		if seen[tc.Name] || tc.Name == "" || len(tc.Paths) == 0 || tc.Reason == "" {
			return Report{}, agent.ErrInput
		}
		seen[tc.Name] = true
		r := control.Resource{Skill: tc.Input.Skill, Ref: tc.Input.Ref}
		if !slices.Contains(acc.Read, r) {
			acc.Read = append(acc.Read, r)
		}
	}
	access := new(control.Access)
	if err := access.Replace([]control.Account{acc}); err != nil {
		return Report{}, err
	}
	p, err := access.Authenticate(token)
	if err != nil {
		return Report{}, err
	}
	s, err := control.Open(ctx, dbPath, access, e)
	if err != nil {
		return Report{}, err
	}
	defer s.Close()
	report := Report{Total: len(labels)}
	for _, tc := range labels {
		r, created, err := s.Submit(ctx, p, tc.Name, tc.Input)
		if err != nil || !created {
			return Report{}, fmt.Errorf("%s: submit failed (%v)", tc.Name, err)
		}
		for range agent.MaxSteps + 1 {
			ok, err := s.WorkOne(ctx)
			if err != nil {
				return Report{}, err
			}
			if !ok {
				break
			}
		}
		r, err = s.Get(ctx, p, r.Task.ID)
		if err != nil {
			return Report{}, err
		}
		tr, err := s.Replay(ctx, p, r.Task.ID)
		if err != nil {
			return Report{}, err
		}
		result := grade(tc, r, tr)
		if len(result.Failures) == 0 {
			report.Passed++
		}
		report.Results = append(report.Results, result)
	}
	return report, nil
}
