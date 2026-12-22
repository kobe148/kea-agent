package skills

import (
	"context"
	"fmt"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// point is for an operator-bound snapshot, rather than an arbitrary time
// range, URL, command or user assertion.
func point(in agent.Input) error {
	if in.Window != "" || in.Reported != nil || in.Question != "" {
		return agent.ErrInput
	}
	return nil
}

// Redis checks one cluster node's view. A healthy slot map alone does not
// establish application latency, write safety or failover readiness.
func Redis(read Reader) Bundle {
	sk := agent.Skill{Name: "redis", Edition: "1", Tools: []string{"cluster_view"}, Validate: point,
		Decide: func(_ agent.Input, steps []agent.Step) agent.Decision {
			if len(steps) == 0 {
				return agent.Decision{Status: agent.Ready, Role: "redis_operator", Options: []string{"cluster_view"}}
			}
			f := steps[0].Fact
			v := f.Values
			summary := fmt.Sprintf("节点采样时间 %s，正常槽位 %s / 16384，疑似故障 %s，确认故障 %s。", v["observed"], v["ok"], v["pfail"], v["fail"])
			switch {
			case v["state"] != "ok" || v["ok"] != "16384":
				return agent.Decision{Status: agent.Review, Reason: "cluster_degraded", Answer: summary + "请交叉检查其他节点视图。"}
			case v["link"] == "down":
				return agent.Decision{Status: agent.Review, Reason: "replication_down", Answer: summary + "副本复制连接已断开。"}
			default:
				return agent.Decision{Status: agent.Done, Reason: "slots_covered", Answer: summary + "该节点视角下槽位覆盖正常，仍需独立验证容灾能力。"}
			}
		}}
	return Bundle{Skill: sk, Tools: []agent.Tool{{Name: "cluster_view", Description: "Read CLUSTER INFO and INFO replication on a named node", Read: read, Validate: checkRedis}}}
}

func checkRedis(_ agent.Query, f agent.Fact) error {
	v := f.Values
	if (f.Source != "redis/node-v1" && f.Source != "sample/redis-v1") || len(v) != 10 {
		return agent.ErrEvidence
	}
	if _, err := time.Parse(time.RFC3339Nano, v["observed"]); err != nil {
		return agent.ErrEvidence
	}
	if v["state"] != "ok" && v["state"] != "fail" {
		return agent.ErrEvidence
	}
	slots := make(map[string]int64)
	for _, k := range []string{"assigned", "ok", "pfail", "fail", "nodes", "primaries"} {
		n, ok := unsigned(v[k])
		if !ok || n > 65535 {
			return agent.ErrEvidence
		}
		slots[k] = n
	}
	if slots["assigned"] > 16384 || slots["ok"]+slots["pfail"]+slots["fail"] != slots["assigned"] ||
		slots["nodes"] < 1 || slots["primaries"] > slots["nodes"] || slots["assigned"] > 0 && slots["primaries"] == 0 {
		return agent.ErrEvidence
	}
	if v["role"] == "master" && v["link"] == "na" || v["role"] == "slave" && (v["link"] == "up" || v["link"] == "down") {
		return nil
	}
	return agent.ErrEvidence
}

func SampleRedis(_ context.Context, q agent.Query) (agent.Fact, error) {
	if q.Owner.Tenant != "demo" || q.Input.Ref != "cache" && q.Input.Ref != "cache-gap" {
		return agent.Fact{}, agent.ErrUnavailable
	}
	v := map[string]string{"observed": "2026-06-01T12:00:00Z", "state": "ok", "assigned": "16384", "ok": "16384", "pfail": "0", "fail": "0", "nodes": "6", "primaries": "3", "role": "master", "link": "na"}
	if q.Input.Ref == "cache-gap" {
		v["state"], v["assigned"], v["ok"] = "fail", "16383", "16383"
	}
	return agent.Fact{Tenant: "demo", Ref: q.Input.Ref, Tool: "cluster_view", Source: "sample/redis-v1", Values: v}, nil
}
