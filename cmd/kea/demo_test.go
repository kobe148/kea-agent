package main

import (
	"os"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestDemoIsOfflineAndComplete(t *testing.T) {
	// Deliberately put an invalid operator config in the current directory.
	// A demo must never attempt to read it, even when run from a live state dir.
	t.Chdir(t.TempDir())
	if err := os.WriteFile("runtime.local.json", []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	var inputs []agent.Input
	if err := demo(t.Context(), []string{"-list"}, func(v any) error { inputs = v.([]agent.Input); return nil }); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{
		"reconcile": "page_api_gap", "knowledge": "cited_passage", "analytics": "increase",
		"incident": "propose_ticket", "code_review": "defer_in_loop", "delivery": "report_incomplete",
		"redis": "cluster_degraded", "websocket": "slow_echo",
		"perp_quality": "watermark_gap", "perp_latency": "latency_over_budget", "perp_trader": "profit_explained",
		"perp_risk": "orders_unresolved", "perp_reconcile": "missing_entry", "perp_position": "position_checked",
	}
	for _, in := range inputs {
		events := 0
		var last agent.Decision
		err := demo(t.Context(), []string{in.Skill}, func(v any) error {
			switch value := v.(type) {
			case agent.Event:
				if value.Kind == "step.verified" {
					events++
				}
			case agent.Decision:
				last = value
			}
			return nil
		})
		if err != nil || events == 0 || last.Reason == "" || last.Reason != reasons[in.Skill] {
			t.Fatalf("%s: events=%d, decision=%v err=%v", in.Skill, events, last, err)
		}
		if in.Skill == "incident" && last.Status != agent.Approval {
			t.Fatal("demo bypassed review")
		}
		delete(reasons, in.Skill)
	}
	if len(reasons) > 0 {
		t.Fatalf("missing skills: %v", reasons)
	}
	if err := demo(t.Context(), []string{"unknown"}, func(any) error { t.Fatal("unexpected output"); return nil }); err == nil {
		t.Fatal("unknown example accepted")
	}
}
