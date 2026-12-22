package skills

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// IncidentSample is a normalized five-minute service observation. Missing
// counters are not equivalent to a zero-error window. No raw logs are stored.
type IncidentSample struct {
	Tenant   string `json:"tenant"`
	Ref      string `json:"ref"`
	Window   string `json:"window"`
	Requests *int64 `json:"requests"`
	Errors   *int64 `json:"errors"`
	P95MS    *int64 `json:"p95_ms"`
	Symptom  string `json:"symptom"`
	Change   string `json:"change"`
}

// Incident coordinates a signal analyst and a change investigator. Each
// agent chooses within its own role. Neither is allowed to open a ticket.
func Incident(samples []IncidentSample) (Bundle, error) {
	rows := make(map[metricKey]IncidentSample)
	for _, row := range samples {
		k := metricKey{row.Tenant, row.Ref, row.Window}
		if _, dup := rows[k]; dup || row.Tenant == "" || row.Ref == "" || !fiveMinutes(row.Window) ||
			row.Requests == nil || row.Errors == nil || row.P95MS == nil {
			return Bundle{}, agent.ErrInput
		}
		row.Requests, row.Errors, row.P95MS = new(*row.Requests), new(*row.Errors), new(*row.P95MS)
		rows[k] = row
	}
	read := func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		if err := ctx.Err(); err != nil {
			return agent.Fact{}, err
		}
		row, ok := rows[metricKey{q.Owner.Tenant, q.Input.Ref, q.Input.Window}]
		if !ok {
			return agent.Fact{}, agent.ErrUnavailable
		}
		f := agent.Fact{Tenant: row.Tenant, Ref: row.Ref, Window: row.Window, Tool: q.Tool, Source: q.Tool + "/5m-v1"}
		switch q.Tool {
		case "traffic":
			f.Values = map[string]string{"requests": strconv.FormatInt(*row.Requests, 10), "errors": strconv.FormatInt(*row.Errors, 10)}
		case "latency":
			f.Values = map[string]string{"p95_ms": strconv.FormatInt(*row.P95MS, 10)}
		case "symptoms":
			f.Values = map[string]string{"class": row.Symptom}
		case "changes":
			f.Values = map[string]string{"type": row.Change}
		default:
			return agent.Fact{}, agent.ErrDenied
		}
		return f, nil
	}
	sk := agent.Skill{Name: "incident", Edition: "1", Tools: []string{"traffic", "latency", "symptoms", "changes"},
		Snapshot: func(o agent.Owner, in agent.Input) string {
			return snapshotID(rows[metricKey{o.Tenant, in.Ref, in.Window}])
		},
		Agents: map[string]agent.Specialist{
			"signals":       {Brief: "Check request errors and tail latency.", MaxReads: 2},
			"investigation": {Brief: "Corroborate the alert and look for changes. Do not assign cause.", MaxReads: 2},
		},
		Validate: func(in agent.Input) error {
			if !fiveMinutes(in.Window) || in.Reported != nil {
				return agent.ErrInput
			}
			return nil
		}, Decide: incident,
	}
	var tools []agent.Tool
	for _, n := range sk.Tools {
		tools = append(tools, agent.Tool{Name: n, Description: "Read normalized five-minute " + n, Read: read, Validate: checkSignal})
	}
	return Bundle{Skill: sk, Tools: tools}, nil
}

func fiveMinutes(window string) bool {
	t, err := time.Parse(time.RFC3339, window)
	return err == nil && t.UTC().Format(time.RFC3339) == window && t.Minute()%5 == 0 && t.Second() == 0
}

func checkSignal(q agent.Query, f agent.Fact) error {
	if f.Source != q.Tool+"/5m-v1" {
		return agent.ErrEvidence
	}
	v := f.Values
	switch q.Tool {
	case "traffic":
		n, ok := unsigned(v["requests"])
		failed, ok2 := unsigned(v["errors"])
		if len(v) == 2 && ok && ok2 && n <= 1e9 && failed <= n {
			return nil
		}
	case "latency":
		ms, ok := unsigned(v["p95_ms"])
		if len(v) == 1 && ok && ms <= 3600000 {
			return nil
		}
	case "symptoms":
		if len(v) == 1 && (v["class"] == "timeout" || v["class"] == "reset" || v["class"] == "none") {
			return nil
		}
	case "changes":
		if len(v) == 1 && (v["type"] == "deployment" || v["type"] == "none" || v["type"] == "unknown") {
			return nil
		}
	}
	return agent.ErrEvidence
}

func incident(_ agent.Input, p []agent.Step) agent.Decision {
	facts := make(map[string]map[string]string)
	for _, s := range p {
		facts[s.Fact.Tool] = s.Fact.Values
	}
	missing := func(names ...string) []string {
		var todo []string
		for _, n := range names {
			if facts[n] == nil {
				todo = append(todo, n)
			}
		}
		return todo
	}
	if todo := missing("traffic", "latency"); len(todo) > 0 {
		return agent.Decision{Status: agent.Ready, Role: "signals", Options: todo}
	}
	total, _ := unsigned(facts["traffic"]["requests"])
	failed, _ := unsigned(facts["traffic"]["errors"])
	latency, _ := unsigned(facts["latency"]["p95_ms"])
	if total < 100 {
		return agent.Decision{Status: agent.Review, Reason: "small_sample", Answer: "窗口请求样本不足，请扩大范围核查。"}
	}
	// Sample policy: at least 5% failed requests or 500 ms P95. Both
	// thresholds and the minimum sample need service-specific calibration.
	highFailures, highLatency := failed*100 >= total*5, latency >= 500
	if !highFailures && !highLatency {
		return agent.Decision{Status: agent.Done, Reason: "below_threshold", Answer: "该窗口未达到示例告警阈值。"}
	}
	if todo := missing("symptoms", "changes"); len(todo) > 0 {
		return agent.Decision{Status: agent.Ready, Role: "investigation", Options: todo,
			Hint: fmt.Sprintf("Alert signals: errors=%t, latency=%t.", highFailures, highLatency)}
	}
	if facts["symptoms"]["class"] == "none" || facts["changes"]["type"] == "unknown" {
		return agent.Decision{Status: agent.Review, Reason: "uncorroborated", Answer: "信号缺少日志佐证或变更信息，请人工复核。"}
	}
	return agent.Decision{Status: agent.Approval, Reason: "propose_ticket",
		Answer: fmt.Sprintf("窗口内 %d 次请求中 %d 次失败，P95 为 %d 毫秒，错误分类为 %s，变更记录为 %s。建议创建本地排查工单，因果关系待核实。",
			total, failed, latency, facts["symptoms"]["class"], facts["changes"]["type"])}
}

func SampleIncidents() []IncidentSample {
	return []IncidentSample{
		{Tenant: "demo", Ref: "checkout", Window: "2026-06-01T12:00:00Z", Requests: new(int64(1200)), Errors: new(int64(120)), P95MS: new(int64(970)), Symptom: "timeout", Change: "deployment"},
		{Tenant: "demo", Ref: "checkout", Window: "2026-06-01T12:05:00Z", Requests: new(int64(1300)), Errors: new(int64(2)), P95MS: new(int64(95)), Symptom: "none", Change: "none"},
		{Tenant: "demo", Ref: "checkout", Window: "2026-06-01T12:10:00Z", Requests: new(int64(100)), Errors: new(int64(5)), P95MS: new(int64(499)), Symptom: "none", Change: "none"},
		{Tenant: "demo", Ref: "checkout", Window: "2026-06-01T12:15:00Z", Requests: new(int64(5)), Errors: new(int64(2)), P95MS: new(int64(800)), Symptom: "timeout", Change: "none"},
	}
}
