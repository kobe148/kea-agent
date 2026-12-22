package skills

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/sandbox"
)

// DailyPair is one authorized, versioned export of gross receipts. Amounts
// are non-negative integer USD cents. A pointer keeps missing values distinct
// from a measured zero. A non-final window cannot support a trend claim.
type DailyPair struct {
	Tenant   string `json:"tenant"`
	Ref      string `json:"ref"`
	Window   string `json:"window"`
	Baseline string `json:"baseline"`
	Current  *int64 `json:"current"`
	Previous *int64 `json:"previous"`
	Unit     string `json:"unit"`
	Final    bool   `json:"final"`
}

type metricKey struct{ tenant, ref, day string }

// Analytics binds a local, immutable metric export to a sandboxed comparison.
// Both the host and the guest compute direction. Only the host is trusted to
// validate the sign, date alignment, units and completeness on replay.
func Analytics(rows []DailyPair) (Bundle, error) {
	data := make(map[metricKey]DailyPair, len(rows))
	for _, row := range rows {
		key := metricKey{row.Tenant, row.Ref, row.Window}
		if _, dup := data[key]; dup || row.Tenant == "" || row.Ref == "" || row.Current == nil || row.Previous == nil ||
			*row.Current < 0 || *row.Previous < 0 || row.Unit != "usd_cent" || !consecutive(row.Window, row.Baseline) {
			return Bundle{}, agent.ErrInput
		}
		row.Current, row.Previous = new(*row.Current), new(*row.Previous)
		data[key] = row
	}
	tool := agent.Tool{Name: "daily_delta", Description: "Compare two consecutive UTC gross receipts using a pinned Wasm rule",
		Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
			row, ok := data[metricKey{q.Owner.Tenant, q.Input.Ref, q.Input.Window}]
			if !ok {
				return agent.Fact{}, agent.ErrUnavailable
			}
			direction, err := sandbox.Compare(ctx, *row.Current, *row.Previous)
			if err != nil {
				return agent.Fact{}, err
			}
			return agent.Fact{Tenant: row.Tenant, Ref: row.Ref, Window: row.Window, Tool: "daily_delta", Source: "gross-receipts/v1",
				Values: map[string]string{"current": strconv.FormatInt(*row.Current, 10), "previous": strconv.FormatInt(*row.Previous, 10),
					"baseline": row.Baseline, "unit": row.Unit, "final": strconv.FormatBool(row.Final), "direction": strconv.Itoa(int(direction))}}, nil
		},
		Validate: func(q agent.Query, f agent.Fact) error {
			v := f.Values
			current, ok := unsigned(v["current"])
			previous, ok2 := unsigned(v["previous"])
			if f.Source != "gross-receipts/v1" || len(v) != 6 || !ok || !ok2 || v["unit"] != "usd_cent" ||
				!consecutive(q.Input.Window, v["baseline"]) || (v["final"] != "true" && v["final"] != "false") ||
				v["direction"] != strconv.Itoa(cmp.Compare(current, previous)) {
				return agent.ErrEvidence
			}
			return nil
		}}
	sk := agent.Skill{Snapshot: func(o agent.Owner, in agent.Input) string {
		return snapshotID(data[metricKey{o.Tenant, in.Ref, in.Window}])
	}, Name: "analytics", Edition: "1", Tools: []string{"daily_delta"}, Validate: dated, Decide: func(_ agent.Input, p []agent.Step) agent.Decision {
		if len(p) == 0 {
			return agent.Decision{Status: agent.Ready, Role: "analyst", Options: []string{"daily_delta"}}
		}
		v := p[0].Fact.Values
		if v["final"] != "true" {
			return agent.Decision{Status: agent.Review, Reason: "incomplete_window", Answer: "数据尚未结算，等待水位确认。"}
		}
		a, _ := unsigned(v["current"])
		b, _ := unsigned(v["previous"])
		// Both numbers lie in [0,MaxInt64]. Their signed difference fits int64.
		reason := map[string]string{"1": "increase", "0": "unchanged", "-1": "decrease"}[v["direction"]]
		return agent.Decision{Status: agent.Done, Reason: reason, Answer: fmt.Sprintf("实收总额为 %d 美分，前一日为 %d 美分，差额为 %+d 美分。", a, b, a-b)}
	}}
	return Bundle{Skill: sk, Tools: []agent.Tool{tool}}, nil
}

func unsigned(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0 && strconv.FormatInt(n, 10) == s
}

func consecutive(today, yesterday string) bool {
	day, err := time.Parse(time.DateOnly, today)
	return err == nil && day.AddDate(0, 0, -1).Format(time.DateOnly) == yesterday
}

func dated(in agent.Input) error {
	if in.Window == "" || in.Reported != nil {
		return agent.ErrInput
	}
	return validateCase(in)
}

func SamplePairs() []DailyPair {
	return []DailyPair{
		{Tenant: "demo", Ref: "payments", Window: "2026-06-01", Baseline: "2026-05-31", Current: new(int64(12500)), Previous: new(int64(10000)), Unit: "usd_cent", Final: true},
		{Tenant: "demo", Ref: "payments", Window: "2026-06-02", Baseline: "2026-06-01", Current: new(int64(300)), Previous: new(int64(12500)), Unit: "usd_cent", Final: false},
	}
}
