package perp

import (
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Check is a compact receipt, never an arbitrary log line or an order.
// A review result ends the workflow. Later observations cannot override it.
type Check struct {
	Stage  string
	Code   string
	Text   string
	Review bool
	Values map[string]string
}

// Case retains only summaries. Raw journals are not copied into the service
// database or passed to a planner. Digest pins the exact bytes of the export.
type Case struct {
	Tenant, Ref, Window, Digest, Network string
	Reports                              map[string][]Check
}

func number(n int64) string  { return strconv.FormatInt(n, 10) }
func height(n uint64) string { return strconv.FormatUint(n, 10) }

func (c Check) stop(code, text string) Check {
	c.Code, c.Text, c.Review = code, text, true
	return c
}

func quality(p packet) Check {
	s := p.Scope
	v := map[string]string{"network": s.Network, "market": s.Market, "mode": s.Mode, "asset": s.Asset,
		"pool": s.Pool, "from_height": height(s.From), "height": height(s.Height), "mark_version": s.Mark, "rules_version": s.Rules}
	c := Check{Stage: "cut", Values: v}
	if s.Network != "simulation" && s.Network != "hyperliquid-mainnet" && s.Network != "hyperliquid-testnet" ||
		s.Mode != "standard" || s.Asset != "USDC" {
		return c.stop("unsupported_scope", "仅支持单池、单市场、Standard 模式的 USDC 切片。请核实账户模式和抵押品范围。")
	}
	for _, j := range []*journal{p.Source, p.Book} {
		if j != nil && j.Scope != s {
			return c.stop("scope_mismatch", "流水的市场、资金范围、区块、估值或规则版本与目标不符。先按原切点重新导出。")
		}
	}
	if p.State != nil && p.State.Scope != s || p.Views != nil && p.Views.Scope != s {
		return c.stop("scope_mismatch", "独立状态或展示数据的范围与目标不符。请核对清算池、区块和估值版本。")
	}
	w := p.Coverage
	if w == nil {
		return c.stop("coverage_unknown", "缺少连续覆盖证明。先核对各流从起始检查点到目标块的完整性。")
	}
	v["head"], v["fills_through"], v["cash_through"], v["projection_through"] = height(w.Head), height(w.Fills), height(w.Cash), height(w.Projection)
	if w.Proof == "conflict" {
		return c.stop("conflicting_sources", "同一范围的来源冲突。保留原文并隔离受影响区间，禁止按多数票直接放行。")
	}
	if w.Proof != "continuous" {
		return c.stop("coverage_unknown", "区间未证明连续。请核对空块、文件轮转、补数和冲突记录。")
	}
	if w.Head == 0 || w.Head >= 1<<53 || max(w.Fills, w.Cash, w.Projection) > w.Head {
		return c.stop("invalid_watermark", "流进度与节点高度不相容。核对网络、采样时点及进度定义。")
	}
	for _, stream := range []struct {
		name    string
		through uint64
	}{
		{"node", w.Head}, {"fills", w.Fills}, {"cash", w.Cash}, {"projection", w.Projection},
	} {
		if stream.through < s.Height {
			v["stream"], v["behind_blocks"] = stream.name, height(s.Height-stream.through)
			return c.stop("watermark_gap", fmt.Sprintf("%s 只连续覆盖到 %d，距目标 %d 还差 %d 块。检查后续原始记录和消费位点，暂缓该区间的精确核算。", stream.name, stream.through, s.Height, s.Height-stream.through))
		}
	}
	// Use the recorded capture time, never time.Now: offline replay should
	// return the same answer tomorrow and must never imply live freshness.
	at, _ := utc(s.Window)
	captured, ok := utc(w.Captured)
	if !ok || captured.Before(at) || w.MaxAgeMS < 1 || w.MaxAgeMS > 86_400_000 {
		return c.stop("clock_unknown", "缺少可比的 UTC 采样时间或有效时效预算，无法验证采集时效。")
	}
	age := captured.Sub(at)
	// Round up to keep a just-over-budget reading distinguishable in ms.
	ageMS := (age + time.Millisecond - 1).Milliseconds()
	v["age_ms"], v["max_age_ms"] = number(ageMS), number(w.MaxAgeMS)
	if age > time.Duration(w.MaxAgeMS)*time.Millisecond {
		return c.stop("stale_at_capture", "采样时已超出时效预算。核对时钟和积压，再补齐同一批次。")
	}
	c.Code = "cut_covered"
	c.Text = fmt.Sprintf("导出声明的连续区间覆盖到目标块 %d，采样时延 %d ms。仍需独立核账，不能据此判断当前实时状态。", s.Height, ageMS)
	return c
}

// latency is deliberately independent of the ledger gate: a broken ledger
// should still be diagnosable. Never infer a cause from the largest span alone.
func latency(t *timing) Check {
	c := Check{Stage: "trace", Values: map[string]string{}}
	if t == nil || !identifier.MatchString(t.Trace) || t.Aligned == nil || !*t.Aligned ||
		t.Target <= 0 || t.Target > 86_400_000 || len(t.Offsets) != 6 || t.Offsets[0] != 0 ||
		!slices.IsSorted(t.Offsets) || t.Offsets[5] > 86_400_000 {
		return c.stop("trace_incomplete", "需要同一事件、时间已校准的六个有序观测点和明确的耗时预算。")
	}
	names := []string{"collect", "compute", "store", "publish", "client"}
	var longest int64
	var segment string
	for i, name := range names {
		elapsed := t.Offsets[i+1] - t.Offsets[i]
		c.Values[name+"_ms"] = number(elapsed)
		if i == 0 || elapsed > longest {
			longest, segment = elapsed, name
		}
	}
	total := t.Offsets[5]
	c.Values["trace"], c.Values["total_ms"], c.Values["target_ms"], c.Values["longest"] = t.Trace, number(total), number(t.Target), segment
	c.Text = fmt.Sprintf("仅核对计时。单条事件从节点观测到客户端可见共 %d ms，预算 %d ms，最长段 %s 为 %d ms。", total, t.Target, segment, longest)
	if total > t.Target {
		return c.stop("latency_over_budget", c.Text+"请沿同一 trace 检查该段排队和处理耗时，单样本不代表 P99。")
	}
	c.Code = "latency_within_budget"
	return c
}

// analyze checks each immutable export once, off the hot path. Each skill
// reads only the receipts in its own path, stopping at the first blocker.
func analyze(p packet, digest string) (Case, error) {
	s := p.Scope
	r := Case{Network: s.Network, Tenant: s.Tenant, Ref: s.Ref, Window: s.Window, Digest: digest, Reports: make(map[string][]Check)}
	cut := quality(p)
	r.Reports["perp_quality"] = []Check{cut}
	r.Reports["perp_latency"] = []Check{latency(p.Timing)}

	// Validate present journals even for a diagnostic with a blocked cut.
	// Malformed numeric or identity fields must never be silently skipped.
	a, err := readJournal(p.Source)
	if err != nil {
		return Case{}, err
	}
	b, err := readJournal(p.Book)
	if err != nil {
		return Case{}, err
	}
	state, err := readState(p.State)
	if err != nil {
		return Case{}, err
	}
	views, err := readViews(p.Views)
	if err != nil {
		return Case{}, err
	}

	path := []Check{cut}
	if !cut.Review {
		path = append(path, verifyState(p, a, state))
	}
	if !path[len(path)-1].Review {
		path = append(path, compareJournals(p, a, b, state))
	}
	for _, skill := range []string{"perp_reconcile", "perp_position", "perp_trader", "perp_risk"} {
		r.Reports[skill] = path
	}
	if path[len(path)-1].Review {
		return r, nil
	}
	// Give each successful branch its own last step, never a sibling's data.
	base := slices.Clip(path)
	if p.Views != nil {
		r.Reports["perp_reconcile"] = append(base, compareViews(views, state.profit(a)))
	}
	r.Reports["perp_position"] = append(base, position(a, state))
	r.Reports["perp_trader"] = append(base, summary(a, state))
	r.Reports["perp_risk"] = append(base, risk(p.Risk, state))
	return r, nil
}
