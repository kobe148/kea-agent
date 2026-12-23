package browser

import (
	"encoding/json/v2"
	"github.com/kobe148/kea-agent/agent"
	"strings"
	"testing"
)

func TestPlanIsBoundToKnownOperations(t *testing.T) {
	for _, site := range []string{Lab, "pc.example", "node-2.pc.example"} {
		if !ValidHost(site) {
			t.Error(site)
		}
	}
	for _, site := range []string{"https://portal.example", "pc.example/", "*.example", "pc.example?x=token", "127.0.0.1", "localhost", "foo..com", "a-.com", "PC.example", "foo.example:443", strings.Repeat("a", 64) + ".example"} {
		if ValidHost(site) {
			t.Errorf("accepted %q", site)
		}
	}
	start := Action{Op: "inspect"}
	for _, good := range []Action{{Op: "click", Target: "button", Label: "显示延迟"}, {Op: "count", Target: "[role=row]"}, {Op: "sample", Target: "main"}, {Op: "focus", Target: "#table"}, {Op: "click", Target: "[role=tab]", Label: "Chart"}} {
		if !(Plan{start, good}).Valid() {
			t.Error(good)
		}
	}
	for _, bad := range []Action{
		{Op: "inspect"}, {Op: "eval", Target: "main"}, {Op: "count", Target: "[value]"}, {Op: "sample", Target: "body *"},
		{Op: "click", Target: "button", Label: "Transfer"}, {Op: "click", Target: "#hidden", Label: "Details"},
		{Op: "click", Target: "button", Label: ""}, {Op: "click", Target: "button", Label: "Details\n"},
		{Op: "focus", Target: "main", Label: "Title"}, {Op: "focus", Target: "input[type=password]"},
	} {
		if (Plan{start, bad}).Valid() {
			t.Errorf("accepted %+v", bad)
		}
	}
	c := Action{Op: "count", Target: "img"}
	for _, bad := range []Plan{nil, {c}, {start, c, c, c, c, c, c}} {
		if bad.Valid() {
			t.Error(bad)
		}
	}
}

func TestOnlyBoundedObservations(t *testing.T) {
	m := map[string]int64{}
	for _, key := range fields["inspect"] {
		m[key] = 0
	}
	m["width"], m["height"] = 1200, 870
	first := Observation{"inspect", "ok", m}
	end := Observation{"focus", "ok", map[string]int64{"width": 500, "height": 600, "visible": 1, "matches": 1, "covered": 0, "overflow_px": 0}}
	for _, bad := range []Observation{
		{"focus", "ok", map[string]int64{"visible": 1}}, {"count", "ok", map[string]int64{"matches": 2, "visible": 3}},
		{"count", "ok", map[string]int64{"matches": 10000001, "visible": 1}}, {"sample", "ok", map[string]int64{"matches": 1, "visible": 1, "updates": 0, "elapsed_ms": 2, "long_tasks": 0, "max_task_ms": 0}},
		{"click", "ok", map[string]int64{"matches": 2, "visible": 1}}, {"click", "failed", nil}, {"click", "missing", map[string]int64{"secret": 1}},
	} {
		if bad.Valid() {
			t.Error(bad)
		}
	}
	if (Evidence{first, first}).Valid() || (Evidence{end}).Valid() || (Evidence{first, {"click", "missing", nil}, end}).Valid() {
		t.Fatal("invalid prefix")
	}
	check := func(reason string, e Evidence) {
		t.Helper()
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if got := decide(agent.Input{}, []agent.Step{{Fact: agent.Fact{Values: map[string]string{"observations": string(raw)}}}}); got.Reason != reason {
			t.Fatal(reason, got)
		}
	}
	check("browser_observed", Evidence{first, end})
	check("browser_hidden", Evidence{first, {"count", "hidden", nil}})
	end.Metrics["covered"] = 1
	check("browser_layout", Evidence{first, end})
	m["broken_images"] = 1
	check("browser_images", Evidence{first})
	m["resources"], m["requests"], m["http_5xx"] = 1, 1, 1
	check("browser_http_errors", Evidence{first})
	m["opaque"] = 1
	if first.Valid() {
		t.Fatal("double-counted requests")
	}
}
