package skills

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// EchoCount is deliberately small. Report the median and the worst observed
// sample, not a population percentile inferred from five messages.
const EchoCount = 5

func WebSocket(read Reader) Bundle {
	tool := agent.Tool{Name: "echo_rtt", Description: "Time five nonce-checked application echoes on a dedicated test endpoint",
		Read: read, Validate: func(_ agent.Query, f agent.Fact) error {
			if f.Source != "websocket/echo-v1" && f.Source != "sample/echo-v1" || len(f.Values) != 2 {
				return agent.ErrEvidence
			}
			if _, err := time.Parse(time.RFC3339Nano, f.Values["observed"]); err != nil {
				return agent.ErrEvidence
			}
			_, err := timings(f.Values["samples_us"])
			return err
		}}
	sk := agent.Skill{Name: "websocket", Edition: "1", Tools: []string{tool.Name}, Validate: point, Decide: func(_ agent.Input, p []agent.Step) agent.Decision {
		if len(p) == 0 {
			return agent.Decision{Status: agent.Ready, Role: "latency_analyst", Options: []string{tool.Name}}
		}
		values, _ := timings(p[0].Fact.Values["samples_us"])
		slices.Sort(values)
		result := agent.Decision{Status: agent.Done, Reason: "echo_within_target"}
		if values[EchoCount-1] > 100000 {
			result.Status = agent.Review
			result.Reason = "slow_echo"
		}
		result.Answer = fmt.Sprintf("5 次应用回显的中位数为 %d 微秒，最大值为 %d 微秒。该采样不含握手，也无法推断业务推送的单向延迟。", values[2], values[4])
		return result
	}}
	return Bundle{Skill: sk, Tools: []agent.Tool{tool}}
}

func timings(raw string) ([]int64, error) {
	parts := strings.Split(raw, ",")
	if len(parts) != EchoCount {
		return nil, agent.ErrEvidence
	}
	result := make([]int64, len(parts))
	for i, p := range parts {
		n, ok := unsigned(p)
		if !ok || n > 5_000_000 {
			return nil, agent.ErrEvidence
		}
		result[i] = n
	}
	return result, nil
}

func SampleSocket(_ context.Context, q agent.Query) (agent.Fact, error) {
	samples := map[string]string{"echo": "2300,2900,2100,2200,4300", "slow-echo": "2000,2700,160000,2300,1900"}
	raw, ok := samples[q.Input.Ref]
	if q.Owner.Tenant != "demo" || !ok {
		return agent.Fact{}, agent.ErrUnavailable
	}
	return agent.Fact{Tenant: "demo", Ref: q.Input.Ref, Tool: "echo_rtt", Source: "sample/echo-v1",
		Values: map[string]string{"observed": "2026-06-01T12:00:00Z", "samples_us": raw}}, nil
}

// FormatEcho serializes exactly the five observations, in arrival order.
func FormatEcho(samples [EchoCount]int64) string {
	values := make([]string, len(samples))
	for i, n := range samples {
		values[i] = strconv.FormatInt(n, 10)
	}
	return strings.Join(values, ",")
}
