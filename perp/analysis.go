package perp

import "fmt"

type reported struct {
	revisions [3]string
	profits   [3]money
}

func readViews(v *publication) (reported, error) {
	var r reported
	if v == nil {
		return r, nil
	}
	for i, point := range []view{v.Storage, v.API, v.Client} {
		value, err := parseAmount(point.Profit)
		if err != nil || !identifier.MatchString(point.Revision) {
			return reported{}, ErrFormat
		}
		r.profits[i], r.revisions[i] = value, point.Revision
	}
	return r, nil
}

func compareViews(v reported, profit money) Check {
	db, api, client := v.profits[0], v.profits[1], v.profits[2]
	c := Check{Stage: "views", Values: map[string]string{"net_usdc": profit.String(),
		"storage": db.String(), "api": api.String(), "client": client.String(),
		"storage_revision": v.revisions[0], "api_revision": v.revisions[1], "client_revision": v.revisions[2]}}
	switch {
	case v.revisions[0] != v.revisions[1] || v.revisions[1] != v.revisions[2]:
		return c.stop("mixed_revisions", "存储、API 与客户端的发布版本不同。请保留当时响应并按同版核对。")
	case db != profit:
		return c.stop("storage_gap", "已核对的收益与读模型不符。请检查聚合规则、修订批次和读库位点。")
	case api != db:
		return c.stop("api_gap", "同版 API 与读模型的收益不符。请核对缓存键、回源和副本延迟。")
	case client != api:
		return c.stop("client_gap", "同版客户端与 API 收益不符。请检查推送乱序、旧快照覆盖和单位换算。")
	}
	c.Code = "views_matched"
	c.Text = fmt.Sprintf("采样窗口内账本、读模型、API 和客户端收益均为 %s USDC，发布版本 %s。", profit, v.revisions[0])
	return c
}

// Replay signed integer lots rather than inferring direction from notional.
// Crossing zero in a single fill counts as one reversal and one fill.
func position(t totals, s balances) Check {
	lots, peak, turns := s.openLots, max(s.openLots, -s.openLots), 0
	for _, v := range t.legs {
		next := lots + v.lots
		if lots > 0 && next < 0 || lots < 0 && next > 0 {
			turns++
		}
		lots = next
		peak = max(peak, lots, -lots)
	}
	return Check{Stage: "position", Code: "position_checked", Values: map[string]string{
		"opening_lots": number(s.openLots), "closing_lots": number(lots),
		"peak_abs_lots": number(peak), "reversals": number(int64(turns))},
		Text: fmt.Sprintf("期初 %d 手，期末 %d 手，区间绝对持仓峰值 %d 手，单笔反手 %d 次。正数为多头，负数为空头，零为空仓。", s.openLots, lots, peak, turns)}
}

// summary is an attribution for one slice, not an investor ranking. Do not
// infer returns, annualized yields or skill from a change in wallet balance.
func summary(t totals, s balances) Check {
	change := s.closeUPL - s.openUPL
	profit := s.profit(t)
	return Check{Stage: "attribution", Code: "profit_explained", Values: map[string]string{
		"fills": number(int64(t.fills)), "volume_lots": number(t.volume), "realized": t.realized.String(),
		"fees": t.fees.String(), "funding": t.funding.String(), "unrealized_change": change.String(),
		"external_flow": t.flows.String(), "net_usdc": profit.String()},
		Text: fmt.Sprintf("区间净收益 %s USDC。已实现价差 %s，费用净额 %s，资金费 %s，浮盈变化 %s。已剔除外部净流入 %s。共 %d 笔成交、%d 手。", profit, t.realized, t.fees, t.funding, change, t.flows, t.fills, t.volume)}
}

// risk is deliberately a read-only exception report, not a permission check
// for trading. Local pending orders must be reconciled by the order owner.
func risk(policy *limits, s balances) Check {
	c := Check{Stage: "risk", Values: map[string]string{"closing_lots": number(s.closeLots)}}
	if policy == nil || policy.Pending == nil || *policy.Pending < 0 || policy.Limit <= 0 || policy.Limit > maxLots {
		return c.stop("limits_unknown", "未确认未决订单数量或仓位观察阈值。不能推断可交易额度。")
	}
	c.Values["pending_orders"], c.Values["max_abs_lots"] = number(*policy.Pending), number(policy.Limit)
	over := max(s.closeLots, -s.closeLots) > policy.Limit
	if *policy.Pending != 0 && over {
		return c.stop("orders_and_limit", "未决订单尚未核清，期末绝对仓位也已超过观察阈值。请保留预占，分别核实回执、仓位和手数口径。")
	}
	if *policy.Pending != 0 {
		return c.stop("orders_unresolved", "存在未决订单。先核对原始订单及成交回执，保留预占，禁止盲目重发。")
	}
	if over {
		return c.stop("position_over_limit", "期末绝对仓位超过本次观察阈值。请核实手数定义和实际风险边界。")
	}
	c.Code, c.Text = "risk_slice_checked", "样本内未决订单为零，期末仓位未超过观察阈值。未评估清算、保证金和交易权限。"
	return c
}
