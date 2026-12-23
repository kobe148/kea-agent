package perp

import (
	"cmp"
	"fmt"
	"slices"
)

// leg is comparable after amounts have been normalized. Equal totals do not
// imply the same events. ID binds a stable economic leg across both sources.
type leg struct {
	id, kind      string
	height, index uint64
	amount        money
	lots          int64
}

type totals struct {
	legs                           []leg
	realized, fees, funding, flows money
	lots, volume                   int64
	fills                          int
	duplicate                      string
}

func (t totals) cashDelta() money { return t.realized + t.fees + t.funding + t.flows }

func order(a, b leg) int {
	return cmp.Or(cmp.Compare(a.height, b.height), cmp.Compare(a.index, b.index), cmp.Compare(a.id, b.id))
}

// readJournal sorts a private copy by native position. Timestamps alone
// cannot distinguish two fills in the same millisecond. Missing data cannot
// be supplied as an absent field: an explicit empty slice means no events.
func readJournal(j *journal) (totals, error) {
	var t totals
	if j == nil {
		return t, nil
	}
	for _, r := range j.Rows {
		value, err := parseAmount(r.Amount)
		if err != nil || !identifier.MatchString(r.ID) || r.Height <= j.Scope.From || r.Height > j.Scope.Height ||
			r.Index == 0 || r.Index >= 1<<53 || r.Lots < -maxLots || r.Lots > maxLots || (r.Kind == "fill") != (r.Lots != 0) {
			return totals{}, ErrFormat
		}
		switch r.Kind {
		case "fill":
			t.realized += value
			t.lots += r.Lots
			t.volume += max(r.Lots, -r.Lots)
			t.fills++
		case "fee":
			t.fees += value
		case "funding":
			t.funding += value
		case "transfer":
			t.flows += value
		default:
			return totals{}, ErrFormat
		}
		t.legs = append(t.legs, leg{r.ID, r.Kind, r.Height, r.Index, value, r.Lots})
	}
	slices.SortFunc(t.legs, order)
	seen := make(map[string]bool, len(t.legs))
	for i, v := range t.legs {
		if seen[v.id] || i > 0 && t.legs[i-1].height == v.height && t.legs[i-1].index == v.index {
			t.duplicate = v.id
			break
		}
		seen[v.id] = true
	}
	return t, nil
}

type balances struct {
	openCash, closeCash, openUPL, closeUPL money
	openLots, closeLots                    int64
	hasDebt                                bool
}

func readState(s *state) (balances, error) {
	if s == nil {
		return balances{}, nil
	}
	var amounts [6]money
	for i, str := range []string{s.Open.Cash, s.Close.Cash, s.Open.Unrealized, s.Close.Unrealized, s.Open.Debt, s.Close.Debt} {
		v, err := parseAmount(str)
		if err != nil {
			return balances{}, err
		}
		amounts[i] = v
	}
	for _, v := range []*int64{s.Open.Lots, s.Close.Lots} {
		if v == nil || *v < -maxLots || *v > maxLots {
			return balances{}, ErrFormat
		}
	}
	return balances{amounts[0], amounts[1], amounts[2], amounts[3], *s.Open.Lots, *s.Close.Lots, amounts[4] != 0 || amounts[5] != 0}, nil
}

// profit measures the change in equity excluding signed external transfers.
// The endpoints are independent marks. An opening unrealized profit is not
// earned again during the interval. Borrowing is outside this v1 contract.
func (s balances) profit(t totals) money {
	return s.closeCash - s.openCash + s.closeUPL - s.openUPL - t.flows
}

func verifyState(p packet, t totals, s balances) Check {
	c := Check{Stage: "state", Values: map[string]string{}}
	if p.Source == nil || p.State == nil {
		return c.stop("state_missing", "缺少节点规范化流水或独立期初、期末快照。请补齐这些证据，不能用内部账本推导后再自证。")
	}
	if p.Source.Origin == p.State.Origin {
		return c.stop("shared_source", "独立状态和流水使用同一个来源标识。请核实快照的生成路径。")
	}
	if t.duplicate != "" {
		c.Values["id"] = t.duplicate
		return c.stop("source_duplicate", "源流水存在重复分录键或块内位置。核查原始记录后再做比较。")
	}
	// In a single-market slice a flat position cannot carry unrealized PnL.
	// A residual here usually means the export includes another market.
	if s.openLots == 0 && s.openUPL != 0 || s.closeLots == 0 && s.closeUPL != 0 {
		return c.stop("invalid_mark_scope", "空仓快照仍有未实现盈亏。请核查市场范围、结算和估值版本。")
	}
	if s.hasDebt {
		return c.stop("debt_unsupported", "检测到债务。本版不核算借贷、利息或共享抵押品，需转交对应账本。")
	}
	cashGap := s.closeCash - s.openCash - t.cashDelta()
	lotGap := s.closeLots - s.openLots - t.lots
	c.Values["cash_residual"], c.Values["lot_residual"] = cashGap.String(), number(lotGap)
	c.Values["source_rows"] = number(int64(len(t.legs)))
	if cashGap != 0 || lotGap != 0 {
		return c.stop("state_gap", fmt.Sprintf("独立快照减去源流水推算值，现金差 %s USDC，仓位差 %d 手。先查源端和快照范围，暂不归因给下游。", cashGap, lotGap))
	}
	c.Code, c.Text = "state_matched", "源流水可解释独立快照的现金和仓位变化。还需逐笔核对内部账本。"
	return c
}

// firstDifference performs a full outer comparison, in block order. It
// catches compensating omissions and extra zero-value entries even when
// endpoint cash agrees. The count is per leg ID, not per differing field.
func firstDifference(a, b []leg) (string, leg, int) {
	expected := make(map[string]leg, len(a))
	actual := make(map[string]leg, len(b))
	for _, v := range a {
		expected[v.id] = v
	}
	for _, v := range b {
		actual[v.id] = v
	}
	var kind string
	var first leg
	var count int
	record := func(reason string, v leg) {
		if count == 0 || order(v, first) < 0 {
			kind, first = reason, v
		}
		count++
	}
	for _, v := range a {
		other, ok := actual[v.id]
		if !ok {
			record("missing_entry", v)
		} else if v != other {
			if order(other, v) < 0 {
				v = other
			}
			record("changed_entry", v)
		}
	}
	for _, v := range b {
		if _, ok := expected[v.id]; !ok {
			record("extra_entry", v)
		}
	}
	return kind, first, count
}

func compareJournals(p packet, a, b totals, s balances) Check {
	c := Check{Stage: "ledger", Values: map[string]string{}}
	if p.Book == nil {
		return c.stop("book_missing", "缺少内部有效分录。请导出同一范围的账本。")
	}
	if p.Book.Origin == p.Source.Origin || p.Book.Origin == p.State.Origin {
		return c.stop("shared_source", "账本来源标识与节点或独立快照相同，无法独立核对。")
	}
	profit := s.profit(a)
	c.Values["net_usdc"] = profit.String()
	c.Values["book_rows"] = number(int64(len(b.legs)))
	c.Values["cash_residual"] = (a.cashDelta() - b.cashDelta()).String()
	c.Values["lot_residual"] = number(a.lots - b.lots)
	if b.duplicate != "" {
		c.Values["id"] = b.duplicate
		return c.stop("book_duplicate", "内部账本分录键或块内位置重复。请核对幂等键和重放批次。")
	}
	reason, first, count := firstDifference(a.legs, b.legs)
	if count != 0 {
		c.Values["id"], c.Values["kind"], c.Values["first_height"] = first.id, first.kind, height(first.height)
		c.Values["different_legs"] = number(int64(count))
		label := map[string]string{"missing_entry": "缺失", "extra_entry": "多出", "changed_entry": "内容不一致"}[reason]
		candidate := b.cashDelta() - b.flows + s.closeUPL - s.openUPL
		c.Values["book_candidate_usdc"] = candidate.String()
		return c.stop(reason, fmt.Sprintf("首处差异在 H%d 的 %s（%s），内部账本%s，共 %d 个分录键有差异。权益法 %s USDC，按内部流水和同一浮盈变化试算 %s USDC。先复查原文，再隔离重放。", first.height, first.id, first.kind, label, count, profit, candidate))
	}
	c.Code = "ledger_matched"
	c.Text = fmt.Sprintf("本切片的现金、仓位与逐条分录一致，期间净收益 %s USDC。尚未核验客户端展示。", profit)
	return c
}
