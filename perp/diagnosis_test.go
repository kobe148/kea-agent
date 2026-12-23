package perp

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
)

func balanced(t *testing.T) packet {
	t.Helper()
	var p packet
	if err := json.Unmarshal(sample, &p); err != nil {
		t.Fatal(err)
	}
	p.Book.Rows = slices.Clone(p.Source.Rows)
	p.Views = nil
	return p
}

func fixture(t *testing.T, p packet) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkCase(t *testing.T, p packet, skill, want string) Check {
	t.Helper()
	r, err := Parse(fixture(t, p))
	if err != nil {
		t.Fatal(err)
	}
	steps := r.Reports[skill]
	last := steps[len(steps)-1]
	if last.Code != want {
		t.Fatalf("want %s, got %+v", want, last)
	}
	return last
}

func TestExampleReceipts(t *testing.T) {
	cases, err := Examples()
	if err != nil || len(cases) != 8 {
		t.Fatal(err, len(cases))
	}
	c := cases[0].Reports["perp_reconcile"][2]
	if c.Code != "missing_entry" || c.Values["id"] != "U1" || c.Values["first_height"] != "103" || c.Values["net_usdc"] != "296.54" ||
		c.Values["book_candidate_usdc"] != "296.95" || c.Values["cash_residual"] != "-0.41" || !c.Review {
		t.Fatal(c)
	}
	for _, skill := range []string{"perp_position", "perp_trader", "perp_risk"} {
		last := cases[0].Reports[skill]
		if len(last) != 3 || last[2].Code != "missing_entry" {
			t.Fatal("bypassed ledger", skill)
		}
	}
	if c := cases[0].Reports["perp_latency"][0]; c.Code != "latency_over_budget" || c.Values["total_ms"] != "2000" ||
		c.Values["longest"] != "publish" || c.Values["publish_ms"] != "1460" {
		t.Fatal(c)
	}
	for skill, code := range map[string]string{"perp_quality": "cut_covered", "perp_reconcile": "views_matched",
		"perp_trader": "profit_explained", "perp_position": "position_checked", "perp_latency": "latency_within_budget", "perp_risk": "risk_slice_checked"} {
		list := cases[1].Reports[skill]
		c := list[len(list)-1]
		if c.Review || c.Code != code {
			t.Fatal(skill, c)
		}
	}
}

func TestDefectsStopPublication(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		edit         func(*packet)
	}{
		{"same missing leg", "state_gap", func(p *packet) {
			p.Book.Rows = slices.Delete(p.Book.Rows, 4, 5)
			p.Source.Rows = slices.Delete(p.Source.Rows, 4, 5)
		}},
		{"offsetting omissions", "missing_entry", func(p *packet) {
			p.Source.Rows = append(p.Source.Rows, row{"deposit", 102, 7, "transfer", "500", 0}, row{"withdraw", 102, 8, "transfer", "-500", 0})
		}},
		{"zero value duplicate", "book_duplicate", func(p *packet) { p.Book.Rows = append(p.Book.Rows, p.Book.Rows[0]) }},
		{"same position in block", "source_duplicate", func(p *packet) { p.Source.Rows[1].Index = 1 }},
		{"extra", "extra_entry", func(p *packet) { p.Book.Rows = append(p.Book.Rows, row{"x", 102, 3, "fee", "0", 0}) }},
		{"opposite amounts", "changed_entry", func(p *packet) { p.Book.Rows[1].Amount = "-2"; p.Book.Rows[3].Amount = "0" }},
		{"different fill size", "changed_entry", func(p *packet) { p.Book.Rows[0].Lots = 3 }},
		{"different kind", "changed_entry", func(p *packet) { p.Book.Rows[4].Kind = "fee" }},
		{"mark", "scope_mismatch", func(p *packet) { p.State.Scope.Mark = "m-103" }},
		{"pool", "scope_mismatch", func(p *packet) { p.State.Scope.Pool = "second" }},
		{"network", "scope_mismatch", func(p *packet) { p.Book.Scope.Network = "hyperliquid-mainnet" }},
		{"origin", "shared_source", func(p *packet) { p.Book.Origin = p.Source.Origin }},
		{"flat unrealized", "invalid_mark_scope", func(p *packet) { p.State.Open.Unrealized = "35" }},
		{"unknown debt", "debt_unsupported", func(p *packet) { p.State.Close.Debt = "1" }},
		{"unified", "unsupported_scope", func(p *packet) { p.Scope.Mode = "unified" }},
		{"missing cash stream", "watermark_gap", func(p *packet) { p.Coverage.Cash = 101 }},
		{"clock reversal", "clock_unknown", func(p *packet) { p.Coverage.Captured = "2026-05-31T12:00:00Z" }},
		{"clock outdated", "stale_at_capture", func(p *packet) { p.Coverage.Captured = "2026-06-01T12:00:03.000001Z" }},
		{"inconsistent node", "invalid_watermark", func(p *packet) { p.Coverage.Head = 101 }},
		{"missing attestation", "coverage_unknown", func(p *packet) { p.Coverage.Proof = "" }},
		{"disagreement", "conflicting_sources", func(p *packet) { p.Coverage.Proof = "conflict" }},
		{"absent", "state_missing", func(p *packet) { p.State = nil }},
		{"no internal report", "book_missing", func(p *packet) { p.Book = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := balanced(t)
			tc.edit(&p)
			last := checkCase(t, p, "perp_reconcile", tc.reason)
			if tc.reason == "stale_at_capture" && last.Values["age_ms"] != "3001" {
				t.Fatal(last)
			}
			if !last.Review {
				t.Fatal("unsafe success", last)
			}
		})
	}
}

func TestCashFlowAndReversal(t *testing.T) {
	p := balanced(t)
	p.Source.Rows = append(p.Source.Rows, row{"fund", 102, 3, "transfer", "500", 0}, row{"rebate", 102, 4, "fee", "0.000001", 0})
	p.State.Open.Lots = new(int64(1))
	p.Source.Rows[5].Lots = -4
	p.Book.Rows = slices.Clone(p.Source.Rows)
	slices.Reverse(p.Book.Rows)
	p.State.Close.Cash = "2596.540001"
	p.State.Open.Unrealized = "80"
	p.State.Close.Lots = new(int64(-1))
	p.State.Close.Unrealized = "50"
	p.Book.Rows[0].Amount = "0.000001"
	p.Book.Rows[1].Amount = "500.0000"
	c := checkCase(t, p, "perp_trader", "profit_explained")
	if c.Values["net_usdc"] != "66.540001" || c.Values["external_flow"] != "500" || c.Values["unrealized_change"] != "-30" {
		t.Fatal(c)
	}
	c = checkCase(t, p, "perp_position", "position_checked")
	if c.Values["closing_lots"] != "-1" || c.Values["reversals"] != "1" || c.Values["peak_abs_lots"] != "3" {
		t.Fatal(c)
	}
}

func TestPrecisionAndFormat(t *testing.T) {
	for _, s := range []string{"", "-0", "-0.0", "00.1", "1.", ".2", "nan", "1e5", "1.0000001", "+1", " 1", "1000000000.000001", "-1.2-3"} {
		if _, err := parseAmount(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, s := range []string{"0", "-0.000001", "0.123456", "-1000000000", "1000000000", "123.04"} {
		v, err := parseAmount(s)
		if err != nil || v.String() != s {
			t.Fatal(s, v, err)
		}
	}
	for _, bad := range [][]byte{
		bytes.Replace(sample, []byte("{"), []byte(`{"tenant":"x",`), 1),
		bytes.Replace(sample, []byte("{"), []byte(`{"format":"x",`), 1),
		append(slices.Clone(sample), []byte("{}")...),
		[]byte(strings.Repeat("[", 18) + strings.Repeat("]", 18)),
		[]byte(strings.Repeat(" ", MaxBytes+1)),
		append([]byte(`{"bad":null,`), sample[1:]...),
	} {
		if _, err := Parse(bad); !errors.Is(err, ErrFormat) {
			t.Fatal("malformed data accepted")
		}
	}
	for _, edit := range []func(*packet){
		func(p *packet) { p.Book.Scope.Account = "other" }, func(p *packet) { p.Source.Scope.Pool = "" },
		func(p *packet) { p.Book.Scope.Tenant = "other" }, func(p *packet) { p.State.Scope.Ref = "other" },
		func(p *packet) { p.Source.Rows[0].Amount = "1e6" }, func(p *packet) { p.Source.Rows[0].Height = 100 },
		func(p *packet) { p.Source.Rows[0].Kind = "withdrawal" }, func(p *packet) { p.Source.Rows[0].Lots = 0 },
		func(p *packet) { p.Book.Rows[1].Lots = 1 }, func(p *packet) { p.Source.Rows[0].ID = "bad id" },
		func(p *packet) { p.State.Close.Lots = nil }, func(p *packet) { p.State.Close.Unrealized = "" },
	} {
		p := balanced(t)
		edit(&p)
		if _, err := Parse(fixture(t, p)); !errors.Is(err, ErrFormat) {
			t.Fatal("invalid field accepted")
		}
	}
}

func TestDownstreamBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, skill, reason string
		edit                func(*packet)
	}{
		{"storage", "perp_reconcile", "storage_gap", func(p *packet) { p.Views.Storage.Profit = "3" }},
		{"api", "perp_reconcile", "api_gap", func(p *packet) { p.Views.API.Profit = "3" }},
		{"client", "perp_reconcile", "client_gap", func(p *packet) { p.Views.Client.Profit = "3" }},
		{"mixed", "perp_reconcile", "mixed_revisions", func(p *packet) { p.Views.API.Revision = "r16" }},
		{"order", "perp_risk", "orders_unresolved", func(p *packet) { p.Risk.Pending = new(int64(1)) }},
		{"order missing", "perp_risk", "limits_unknown", func(p *packet) { p.Risk.Pending = nil }},
		{"both risk checks", "perp_risk", "orders_and_limit", func(p *packet) {
			p.State.Open.Lots, p.State.Close.Lots, p.Risk.Pending = new(int64(3)), new(int64(4)), new(int64(1))
		}},
		{"risk cap", "perp_risk", "position_over_limit", func(p *packet) {
			p.State.Open.Lots = new(int64(3))
			p.State.Close.Lots = new(int64(4))
		}},
		{"clock", "perp_latency", "trace_incomplete", func(p *packet) { p.Timing.Aligned = new(false) }},
		{"decreasing", "perp_latency", "trace_incomplete", func(p *packet) { p.Timing.Offsets[1] = 300 }},
		{"truncated", "perp_latency", "trace_incomplete", func(p *packet) { p.Timing.Offsets = p.Timing.Offsets[:4] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := balanced(t)
			item := view{"v3", "296.54"}
			p.Views = &publication{p.Scope, item, item, item}
			tc.edit(&p)
			c := checkCase(t, p, tc.skill, tc.reason)
			if !c.Review {
				t.Fatal(c)
			}
		})
	}
}
