package skills

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/kobe148/kea-agent/agent"
)

var packageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9/_~.-]{0,255}$`)

// Delivery inspects an existing go test -json stream. Expected packages are
// configured independently, so a file truncated at a package boundary cannot
// turn a partial run into a successful release check.
func Delivery(files []Artifact) (Bundle, error) {
	for _, f := range files {
		if len(f.Packages) == 0 || len(f.Packages) > 128 {
			return Bundle{}, agent.ErrInput
		}
		for i, name := range f.Packages {
			if !packageName.MatchString(name) || slices.Contains(f.Packages[:i], name) {
				return Bundle{}, agent.ErrInput
			}
		}
	}
	read, err := artifacts(files, ".ndjson", testReport)
	if err != nil {
		return Bundle{}, err
	}
	tool := agent.Tool{Name: "test_report", Description: "Inspect the completion and outcomes of required Go tests", Read: read, Validate: checkReport}
	sk := agent.Skill{Name: "delivery", Edition: "1", Tools: []string{tool.Name}, Validate: point,
		Decide: func(_ agent.Input, p []agent.Step) agent.Decision {
			if len(p) == 0 {
				return agent.Decision{Status: agent.Ready, Role: "release_engineer", Options: []string{tool.Name}}
			}
			v := p[0].Fact.Values
			switch {
			case v["failed"] != "0":
				return agent.Decision{Status: agent.Review, Reason: "tests_failed", Answer: "存在失败的必测包，请检查 " + v["blocker"] + "。"}
			case v["incomplete"] != "0":
				return agent.Decision{Status: agent.Review, Reason: "report_incomplete", Answer: "报告未覆盖全部必测包，请核对 " + v["blocker"] + " 的结束事件。"}
			case v["skipped"] != "0":
				return agent.Decision{Status: agent.Review, Reason: "tests_skipped", Answer: "必测包存在跳过或无测试的情况，请核对 " + v["blocker"] + "。"}
			default:
				return agent.Decision{Status: agent.Done, Reason: "tests_passed", Answer: fmt.Sprintf("%s 个必测包的报告已通过，仍需核对构建产物和发布审批。", v["passed"])}
			}
		}}
	return Bundle{Skill: sk, Tools: []agent.Tool{tool}}, nil
}

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
}

type testPackage struct {
	started, ended, failed, skipped bool
	passed                          int
	running                         map[string]bool
}

// record allows interleaved package streams. Test output lines are evidence
// of neither success nor failure. Only matching run and terminal events count.
func (p *testPackage) record(e testEvent) error {
	if p.ended {
		return agent.ErrEvidence
	}
	if e.Action == "start" {
		if p.started || e.Test != "" {
			return agent.ErrEvidence
		}
		p.started = true
		return nil
	}
	if !p.started {
		return agent.ErrEvidence
	}
	switch e.Action {
	case "output":
		return nil
	case "run":
		if e.Test == "" || p.running[e.Test] {
			return agent.ErrEvidence
		}
		p.running[e.Test] = true
	case "pause", "cont":
		if !p.running[e.Test] {
			return agent.ErrEvidence
		}
	case "pass", "fail", "skip":
		if e.Test == "" {
			p.ended = true
		} else {
			if !p.running[e.Test] {
				return agent.ErrEvidence
			}
			delete(p.running, e.Test)
			if e.Action == "pass" {
				p.passed++
			}
		}
		p.failed = p.failed || e.Action == "fail"
		p.skipped = p.skipped || e.Action == "skip"
	default:
		return agent.ErrEvidence
	}
	return nil
}

func testReport(a Artifact) (map[string]string, error) {
	pkgs := make(map[string]*testPackage)
	for _, name := range a.Packages {
		pkgs[name] = &testPackage{running: make(map[string]bool)}
	}
	for line := range bytes.Lines(a.Data) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev testEvent
		if json.Unmarshal(line, &ev) != nil || pkgs[ev.Package] == nil {
			return nil, agent.ErrEvidence
		}
		if err := pkgs[ev.Package].record(ev); err != nil {
			return nil, err
		}
	}
	counts := make(map[string]int)
	var blocker string
	priority := 0
	for _, name := range a.Packages {
		p := pkgs[name]
		reason, level := "passed", 0
		switch {
		case p.failed:
			reason, level = "failed", 3
		case !p.ended || len(p.running) > 0:
			reason, level = "incomplete", 2
		case p.skipped || p.passed == 0:
			reason, level = "skipped", 1
		}
		if level > priority {
			blocker, priority = name, level
		}
		counts[reason]++
	}
	v := map[string]string{"expected": strconv.Itoa(len(a.Packages)), "blocker": blocker}
	for _, k := range []string{"passed", "failed", "incomplete", "skipped"} {
		v[k] = strconv.Itoa(counts[k])
	}
	return v, nil
}

func checkReport(_ agent.Query, f agent.Fact) error {
	if !artifactReceipt(f, ".ndjson") || len(f.Values) != 8 {
		return agent.ErrEvidence
	}
	n, ok := unsigned(f.Values["expected"])
	if !ok || n == 0 || n > 128 {
		return agent.ErrEvidence
	}
	sum := int64(0)
	for _, k := range []string{"passed", "failed", "incomplete", "skipped"} {
		v, ok := unsigned(f.Values[k])
		if !ok || v > n {
			return agent.ErrEvidence
		}
		sum += v
	}
	blocker := f.Values["blocker"]
	if sum != n || (f.Values["expected"] == f.Values["passed"]) != (blocker == "") || blocker != "" && !packageName.MatchString(blocker) {
		return agent.ErrEvidence
	}
	return nil
}

func SampleReports() []Artifact {
	const start = `{"Action":"start","Package":"example/core"}
{"Action":"run","Package":"example/core","Test":"TestTotals"}
`
	const pass = `{"Action":"pass","Package":"example/core","Test":"TestTotals"}
{"Action":"pass","Package":"example/core"}
`
	const fail = `{"Action":"fail","Package":"example/core","Test":"TestTotals"}
{"Action":"fail","Package":"example/core"}
`
	return []Artifact{
		{Tenant: "demo", Ref: "build-ok", Name: "core.ndjson", Packages: []string{"example/core"}, Data: []byte(start + pass)},
		{Tenant: "demo", Ref: "build-red", Name: "core.ndjson", Packages: []string{"example/core"}, Data: []byte(start + fail)},
		{Tenant: "demo", Ref: "build-partial", Name: "core.ndjson", Packages: []string{"example/core", "example/web"}, Data: []byte(start + pass)},
	}
}
