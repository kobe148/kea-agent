// Package skills contains the business policies bundled with Kea. A policy is
// pure Go. The same policy validates live receipts and offline checkpoints.
package skills

import (
	"context"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// Reader is the only replaceable part of a read-only tool. Even when an
// operator plugs in an external source, the local validator stays in place.
type Reader func(context.Context, agent.Query) (agent.Fact, error)

// Bundle keeps a workflow and its bindings together at the composition root.
type Bundle struct {
	Skill agent.Skill
	Tools []agent.Tool
}

func Registry(bundles ...Bundle) (*agent.Registry, error) {
	var tools []agent.Tool
	var policies []agent.Skill
	for _, b := range bundles {
		tools = append(tools, b.Tools...)
		policies = append(policies, b.Skill)
	}
	return agent.NewRegistry(tools, policies)
}

// Reconcile compares independently sampled values. All amounts are integer
// cents and the time window is a UTC calendar day. No float rounding, guessing
// the day from local time, or extrapolating a root cause from a ratio.
func Reconcile(read Reader) Bundle {
	tools := []agent.Tool{
		{Name: "page", Description: "Read the captured page amount", Read: read, Validate: checkAmount},
		{Name: "api", Description: "Read the API aggregate", Read: read, Validate: checkAmount},
		{Name: "ledger", Description: "Read the posted ledger total", Read: read, Validate: checkAmount},
	}
	return Bundle{Skill: agent.Skill{
		Name: "reconcile", Edition: "1", Tools: []string{"api", "page", "ledger"},
		Validate: validateCase, Decide: reconcile,
	}, Tools: tools}
}

func validateCase(in agent.Input) error {
	if in.Window != "" {
		if _, err := time.Parse(time.DateOnly, in.Window); err != nil {
			return agent.ErrInput
		}
	}
	if in.Reported != nil && *in.Reported < 0 {
		return agent.ErrInput
	}
	return nil
}

func checkAmount(q agent.Query, f agent.Fact) error {
	n, err := strconv.ParseInt(f.Values["amount"], 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != f.Values["amount"] || len(f.Values) != 2 ||
		f.Values["unit"] != "usd_cent" || f.Source != q.Tool+"/daily-v1" {
		return agent.ErrEvidence
	}
	return nil
}

func reconcile(in agent.Input, steps []agent.Step) agent.Decision {
	if in.Window == "" || in.Reported == nil {
		return agent.Decision{Status: agent.Waiting, Reason: "need_window_and_amount", Answer: "请确认 UTC 日期和页面金额（美分）。"}
	}
	// Replay validates each fact before allowing it into this prefix. Keeping
	// the missing state separate from zero matters for empty trading days.
	amounts := make(map[string]int64, len(steps))
	for _, s := range steps {
		amounts[s.Fact.Tool], _ = strconv.ParseInt(s.Fact.Values["amount"], 10, 64)
	}
	page, seenPage := amounts["page"]
	api, seenAPI := amounts["api"]
	if seenPage && page != *in.Reported {
		return agent.Decision{Status: agent.Review, Reason: "report_conflict", Answer: "用户描述与页面采样冲突，请核对时间和对象。"}
	}
	var missing []string
	if !seenAPI {
		missing = append(missing, "api")
	}
	if !seenPage {
		missing = append(missing, "page")
	}
	if len(missing) > 0 {
		return agent.Decision{Status: agent.Ready, Role: "investigator", Options: missing, Hint: "Compare page and API. Either read is safe. Prefer the API baseline."}
	}
	if page == api {
		return agent.Decision{Status: agent.Done, Reason: "observed_match", Answer: "用户描述、页面和接口在该日期一致，未核对底账。"}
	}
	ledger, seenLedger := amounts["ledger"]
	if !seenLedger {
		return agent.Decision{Status: agent.Ready, Role: "auditor", Options: []string{"ledger"}}
	}
	switch ledger {
	case api:
		return agent.Decision{Status: agent.Done, Reason: "page_api_gap", Answer: "页面与接口不一致，接口与底账一致。仍需核对页面缓存和聚合过程。"}
	case page:
		return agent.Decision{Status: agent.Done, Reason: "api_ledger_gap", Answer: "接口与底账不一致，页面与底账一致。仍需核对接口口径与数据水位。"}
	default:
		return agent.Decision{Status: agent.Review, Reason: "three_way_conflict", Answer: "三个来源均不同，需人工核对数据时点与范围。"}
	}
}

// SampleAmounts is a small synthetic data source for local development. It
// deliberately has no wildcard tenant, no fallback day and no default zero.
func SampleAmounts(_ context.Context, q agent.Query) (agent.Fact, error) {
	if q.Owner.Tenant != "demo" || q.Input.Window != "2026-06-01" {
		return agent.Fact{}, agent.ErrUnavailable
	}
	values, ok := map[string][3]int64{
		"order-42": {400, 200, 200},
		"order-43": {400, 200, 400},
		"order-44": {400, 200, 300},
		"order-45": {0, 0, 0},
		"order-46": {math.MaxInt64, math.MaxInt64, math.MaxInt64},
	}[q.Input.Ref]
	if !ok {
		return agent.Fact{}, agent.ErrUnavailable
	}
	index, ok := map[string]int{"page": 0, "api": 1, "ledger": 2}[q.Tool]
	if !ok {
		return agent.Fact{}, errors.New("unknown amount source")
	}
	return agent.Fact{Tenant: "demo", Ref: q.Input.Ref, Window: "2026-06-01", Tool: q.Tool, Source: q.Tool + "/daily-v1",
		Values: map[string]string{"amount": strconv.FormatInt(values[index], 10), "unit": "usd_cent"}}, nil
}
