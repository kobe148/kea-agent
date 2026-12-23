// Package browser defines a small language for an explicitly authorized
// Chrome tab. It accepts bounded measurements rather than DOM snapshots,
// cookies, arbitrary JavaScript, page URLs, response bodies or screenshots.
package browser

import (
	"context"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

const Skill = "browser"
const Lab = "local-tab"

type Action struct {
	Op     string `json:"op"`
	Target string `json:"target,omitempty"`
	Label  string `json:"label,omitempty"`
}
type Plan []Action

var (
	hostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}$`)
	label    = regexp.MustCompile(`(?i)^(显示延迟|查看详情|展开|收起|图表|概览|行情|明细|列表|历史记录|Overview|Chart|Details|Expand|Collapse|History|Markets)$`)
	simple   = regexp.MustCompile(`^([.#][a-zA-Z_][a-zA-Z0-9_-]{0,62}|main|body|table|canvas|img|button|tr|article|\[role=(tab|row|table|grid|tablist)\]|\[data-testid=[a-zA-Z0-9_-]{1,52}\])$`)
)

// A resource is one exact HTTPS host, or the loopback exercise. There is
// no wildcard, URL, path, credential, query, non-default port or redirect.
func ValidHost(ref string) bool {
	return ref == Lab || len(ref) <= 128 && hostname.MatchString(ref)
}

// A plan always starts with the same page baseline. Clicks require a
// visible, exact label and another human gesture in Chrome. Both ends of
// the bridge enforce this allowlist. No page text becomes a new action.
func (p Plan) Valid() bool {
	if len(p) < 1 || len(p) > 6 || p[0] != (Action{Op: "inspect"}) {
		return false
	}
	for _, a := range p[1:] {
		if !simple.MatchString(a.Target) || strings.TrimSpace(a.Label) != a.Label ||
			strings.ContainsAny(a.Label, "\r\n\t\x00") || !utf8.ValidString(a.Label) || len(a.Label) > 72 {
			return false
		}
		switch a.Op {
		case "count", "sample", "focus":
			if a.Label != "" && a.Target != "button" && a.Target != "[role=tab]" {
				return false
			}
		case "click":
			if !label.MatchString(a.Label) || a.Target != "button" && a.Target != "[role=tab]" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Observations are client attestations. Even a correctly typed observation
// cannot be used to approve a ticket or establish a server-side fact.
type Observation struct {
	Op      string           `json:"op"`
	Code    string           `json:"code"`
	Metrics map[string]int64 `json:"metrics"`
}

var fields = map[string][]string{
	"inspect": {"width", "height", "overflow_px", "ttfb_ms", "dom_ms", "load_ms", "paint_ms",
		"resources", "requests", "opaque", "http_4xx", "http_5xx", "slowest_ms", "broken_images", "rows", "canvases"},
	"count": {"matches", "visible"},
	"sample": {"matches", "visible", "updates", "elapsed_ms", "long_tasks", "max_task_ms",
		"resources", "requests", "opaque", "http_4xx", "http_5xx", "slowest_ms"},
	"focus": {"matches", "visible", "width", "height", "covered", "overflow_px"},
	"click": {"matches", "visible"},
}

func (o Observation) Valid() bool {
	allowed, ok := fields[o.Op]
	if !ok {
		return false
	}
	switch o.Code {
	case "ok":
	case "missing", "hidden", "ambiguous", "covered", "denied", "unavailable":
		return len(o.Metrics) == 0
	default:
		return false
	}
	if len(o.Metrics) != len(allowed) {
		return false
	}
	for _, key := range allowed {
		n, ok := o.Metrics[key]
		if !ok || n < 0 || n > 10000000 {
			return false
		}
	}
	m := o.Metrics
	if o.Op == "inspect" || o.Op == "sample" {
		if m["requests"] > m["resources"] || m["opaque"]+m["http_4xx"]+m["http_5xx"] > m["requests"] || m["requests"] == 0 && m["slowest_ms"] > 0 {
			return false
		}
	}
	switch o.Op {
	case "inspect":
		return m["width"] > 0 && m["height"] > 0
	case "sample":
		if m["elapsed_ms"] < 1000 || m["elapsed_ms"] > 15000 {
			return false
		}
	case "click", "focus":
		if m["matches"] != 1 || m["visible"] != 1 || m["covered"] > 1 {
			return false
		}
	}
	return m["matches"] > 0 && m["visible"] > 0 && m["visible"] <= m["matches"]
}

type Evidence []Observation

func (e Evidence) Valid() bool {
	if len(e) < 1 || len(e) > 6 || e[0].Op != "inspect" {
		return false
	}
	for i, o := range e {
		if !o.Valid() || i > 0 && o.Op == "inspect" || i < len(e)-1 && o.Code != "ok" {
			return false
		}
	}
	return true
}

// A verified checkpoint stores the normalized observations. The ephemeral
// Chrome session secret and operator's selectors never enter the model.
type key struct{}

func WithEvidence(ctx context.Context, e Evidence) context.Context {
	return context.WithValue(ctx, key{}, e)
}

func Waiting() agent.Decision {
	return agent.Decision{Status: agent.Waiting, Reason: "browser_required", Answer: "在 Chrome 打开目标页面，使用 Kea 扩展授权这一页。"}
}

func Bundle() skills.Bundle {
	return skills.Bundle{Skill: agent.Skill{Name: Skill, Edition: "1", DataMode: "browser", Tools: []string{"tab_observation"},
		Validate: func(in agent.Input) error {
			if !ValidHost(in.Ref) || in.Question != "" || in.Thread != "" || in.ReuseWindow || in.Reported != nil || in.Window != "" {
				return agent.ErrInput
			}
			return nil
		}, Decide: decide}, Tools: []agent.Tool{{Name: "tab_observation", Description: "Verify a scoped Chrome observation",
		Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
			e, ok := ctx.Value(key{}).(Evidence)
			if !ok || !e.Valid() {
				return agent.Fact{}, agent.ErrEvidence
			}
			raw, err := json.Marshal(e, json.Deterministic(true))
			if err != nil {
				return agent.Fact{}, agent.ErrEvidence
			}
			return agent.Fact{Tenant: q.Owner.Tenant, Ref: q.Input.Ref, Tool: q.Tool, Source: "chrome/tab-v1",
				Values: map[string]string{"observations": string(raw)}}, nil
		}, Validate: func(q agent.Query, f agent.Fact) error {
			var e Evidence
			if f.Source != "chrome/tab-v1" || len(f.Values) != 1 || json.Unmarshal([]byte(f.Values["observations"]), &e, json.RejectUnknownMembers(true)) != nil || !e.Valid() {
				return agent.ErrEvidence
			}
			return nil
		}}}}
}

func decide(_ agent.Input, steps []agent.Step) agent.Decision {
	if len(steps) == 0 {
		return agent.Decision{Status: agent.Ready, Role: "observer", Options: []string{"tab_observation"}}
	}
	var e Evidence
	if json.Unmarshal([]byte(steps[0].Fact.Values["observations"]), &e) != nil || !e.Valid() {
		return agent.Decision{}
	}
	last := e[len(e)-1]
	review := func(reason, text string) agent.Decision {
		return agent.Decision{Status: agent.Review, Reason: reason, Answer: text}
	}
	if last.Code != "ok" {
		return review("browser_"+last.Code, "当前标签页未完成指定检查。核对页面状态、目标元素和遮挡情况。")
	}
	m := e[0].Metrics
	if slices.ContainsFunc(e, func(o Observation) bool { return o.Metrics["http_5xx"]+o.Metrics["http_4xx"] > 0 }) {
		return review("browser_http_errors", "浏览器观察到失败的 HTTP 请求。需结合请求时间与服务端日志定位。")
	}
	if slices.ContainsFunc(e, func(o Observation) bool { return o.Metrics["covered"] > 0 || o.Metrics["overflow_px"] > 0 }) {
		return review("browser_layout", "页面有横向溢出或目标中心被遮挡，请复核视口与布局。")
	}
	if m["broken_images"] > 0 {
		return review("browser_images", "检测到加载失败的图片，需核对静态资源与访问策略。")
	}
	return agent.Decision{Status: agent.Done, Reason: "browser_observed", Answer: "已采集当前标签页的可见信号。跨域不可见的状态、登录权限和业务数据正确性仍需独立核对。"}
}
