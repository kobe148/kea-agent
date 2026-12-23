package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/perp"
	"github.com/kobe148/kea-agent/skills"
)

const exampleWindow = "2026-06-01T12:00:00Z"

// These are also the only initial grants in a new synthetic service.
var perpDemos = []agent.Input{
	{Skill: "perp_quality", Ref: "gap", Window: exampleWindow},
	{Skill: "perp_reconcile", Ref: "case-42", Window: exampleWindow},
	{Skill: "perp_position", Ref: "settled", Window: exampleWindow},
	{Skill: "perp_trader", Ref: "settled", Window: exampleWindow},
	{Skill: "perp_risk", Ref: "pending", Window: exampleWindow},
	{Skill: "perp_latency", Ref: "case-42", Window: exampleWindow},
}

type finding struct {
	Skill string `json:"skill"`
	agent.Decision
	Evidence []agent.Fact `json:"evidence"`
}

// Exclude wall time, run IDs and the raw export. Repeating an offline
// investigation on the same bytes must give a byte-identical report.
type brief struct {
	Mode    string    `json:"data_mode"`
	Network string    `json:"network"`
	Ref     string    `json:"ref"`
	Window  string    `json:"window"`
	Digest  string    `json:"input_digest"`
	Review  bool      `json:"review"`
	Results []finding `json:"results"`
}

// codeOnly is a positive list for model-assisted triage. Never copy raw
// facts, amounts, identifiers, digests, times, paths or interpolated text.
// The reason and skill come from program-defined constants in this catalog.
type codeOnly struct {
	Skill  string       `json:"skill"`
	Status agent.Status `json:"status"`
	Reason string       `json:"reason"`
}
type codeReport struct {
	Mode   string     `json:"data_mode"`
	Checks []codeOnly `json:"checks"`
}

var errReview = errors.New("perp: one or more checks require review")

// investigate never loads a service config or opens a database. Only an
// explicit file argument can select operator data. Even a missing path must
// not be allowed to turn a failed pipeline into a passing example run.
func investigate(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) > 0 && args[0] == "scan" {
		return inspectBlocks(ctx, args[1:], stdin, out)
	}
	f := flag.NewFlagSet("perp", flag.ContinueOnError)
	f.Usage = func() {
		fmt.Fprintln(f.Output(), "kea perp [options] | kea perp scan -file FILE -from FIRST -to LAST")
		f.PrintDefaults()
	}
	file := f.String("file", "", "one normalized export or - for stdin")
	example := f.String("example", "case-42", "case-42, settled, gap, pending, omitted, mixed, stale, delayed-view")
	template := f.Bool("template", false, "print a synthetic kea.perp/v1 input")
	only := f.String("skill", "", "one perp_* skill (default all six)")
	structured := f.Bool("json", false, "write the deterministic report with verified evidence")
	codes := f.Bool("codes", false, "JSON containing only source mode and fixed result codes")
	strict := f.Bool("strict", false, "return a nonzero exit code on review")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *codes && *structured {
		return agent.ErrInput
	}
	if *template {
		if f.NFlag() != 1 {
			return agent.ErrInput
		}
		_, err := out.Write(perp.Template())
		return err
	}
	used := make(map[string]bool)
	f.Visit(func(v *flag.Flag) { used[v.Name] = true })
	if used["file"] && (*file == "" || used["example"]) || used["skill"] && *only == "" {
		return agent.ErrInput
	}
	item, mode, err := selectPerp(*file, *example, stdin)
	if err != nil {
		return err
	}
	report, err := diagnose(ctx, item, mode, *only)
	if err != nil {
		return err
	}
	if *structured || *codes {
		var output any = report
		if *codes {
			safe := codeReport{Mode: mode}
			for _, r := range report.Results {
				safe.Checks = append(safe.Checks, codeOnly{r.Skill, r.Status, r.Reason})
			}
			output = safe
		}
		data, err := json.Marshal(output, json.Deterministic(true))
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintln(out, string(data)); err != nil {
			return err
		}
	} else if _, err := io.WriteString(out, report.text()); err != nil {
		return err
	}
	if *strict && report.Review {
		return errReview
	}
	return nil
}

func selectPerp(file, example string, stdin io.Reader) (perp.Case, string, error) {
	if file == "" {
		cases, err := perp.Examples()
		if err != nil {
			return perp.Case{}, "", err
		}
		for _, item := range cases {
			if item.Ref == example {
				return item, "example", nil
			}
		}
		return perp.Case{}, "", agent.ErrInput
	}
	// The local operator selects a single file. The HTTP service has a
	// separate allowlist and never accepts a file name in a request.
	if file != "-" {
		st, err := os.Lstat(file)
		if err != nil || !st.Mode().IsRegular() || st.Size() > perp.MaxBytes {
			return perp.Case{}, "", perp.ErrFormat
		}
		f, err := os.Open(file)
		if err != nil {
			return perp.Case{}, "", perp.ErrFormat
		}
		defer f.Close()
		stdin = f
	}
	item, err := readPerp(stdin)
	return item, "export", err
}

func readPerp(r io.Reader) (perp.Case, error) {
	raw, err := io.ReadAll(io.LimitReader(r, perp.MaxBytes+1))
	if err != nil {
		return perp.Case{}, perp.ErrFormat
	}
	return perp.Parse(raw)
}

// Run the very same catalog, manifest permissions and receipt checks as
// the service. A terminal review cannot be overwritten by another skill.
func diagnose(ctx context.Context, item perp.Case, mode, only string) (brief, error) {
	bundles, err := skills.Perpetuals([]perp.Case{item})
	if err != nil {
		return brief{}, err
	}
	for i := range bundles {
		bundles[i].Skill.DataMode = mode
	}
	registry, err := skills.Catalog(nil, bundles...)
	if err != nil {
		return brief{}, err
	}
	e := agent.Engine{Registry: registry}
	owner := agent.Owner{Tenant: item.Tenant, Actor: "local"}
	report := brief{Mode: mode, Network: item.Network, Ref: item.Ref, Window: item.Window, Digest: item.Digest}
	for _, ex := range perpDemos {
		if only != "" && only != ex.Skill {
			continue
		}
		in := agent.Input{Skill: ex.Skill, Ref: item.Ref, Window: item.Window}
		task, err := registry.Start("offline-"+in.Skill, owner, in)
		if err != nil {
			return brief{}, err
		}
		result, err := e.Run(ctx, task, nil)
		if err != nil {
			return brief{}, err
		}
		entry := finding{Skill: in.Skill, Decision: result.Next}
		for _, step := range result.Task.Steps {
			entry.Evidence = append(entry.Evidence, step.Fact)
		}
		report.Results = append(report.Results, entry)
		report.Review = report.Review || entry.Status == agent.Review
	}
	if len(report.Results) == 0 {
		return brief{}, agent.ErrInput
	}
	return report, nil
}

// Several checks can share a single blocker. Print it once, retaining
// every impacted skill name and the original diagnostic code.
func (b brief) text() string {
	var text strings.Builder
	fmt.Fprintf(&text, "Kea · 只读排查 | %s / %s | %s | %s\n", b.Mode, b.Network, b.Ref, b.Window)
	fmt.Fprintln(&text, "仅反映导出样本。未连接节点或交易系统，未提交任何变更。")
	groups := map[string][]string{}
	for _, r := range b.Results {
		groups[r.Reason] = append(groups[r.Reason], r.Skill)
	}
	for _, r := range b.Results {
		names, ok := groups[r.Reason]
		if !ok {
			continue
		}
		delete(groups, r.Reason)
		fmt.Fprintf(&text, "\n[%s · %s] %s\n%s\n", r.Status, r.Reason, strings.Join(names, ", "), r.Answer)
	}
	fmt.Fprintf(&text, "\n输入 SHA-256  %s\n", b.Digest)
	return text.String()
}

// loadPerp binds operator exports at startup. The service's private state
// directory is trusted. Check the artifacts directory itself before opening
// a confined root and reject nonregular, linked or group-readable files.
func loadPerp(dir string, bindings []FileBinding) ([]perp.Case, error) {
	if bindings == nil {
		return perp.Examples()
	}
	if len(bindings) == 0 {
		return []perp.Case{}, nil
	}
	if len(bindings) > 32 {
		return nil, agent.ErrLimit
	}
	path := filepath.Join(dir, "artifacts")
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, agent.ErrPolicy
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, agent.ErrPolicy
	}
	defer root.Close()
	var cases []perp.Case
	for _, b := range bindings {
		item, err := readBinding(root, b)
		if err != nil {
			return nil, err
		}
		cases = append(cases, item)
	}
	return cases, nil
}

func readBinding(root *os.Root, b FileBinding) (perp.Case, error) {
	if filepath.Base(b.Name) != b.Name || !strings.HasSuffix(b.Name, ".json") || b.Packages != nil {
		return perp.Case{}, agent.ErrPolicy
	}
	before, err := root.Lstat(b.Name)
	if err != nil || !before.Mode().IsRegular() {
		return perp.Case{}, agent.ErrPolicy
	}
	f, err := root.Open(b.Name)
	if err != nil {
		return perp.Case{}, agent.ErrPolicy
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(before, st) || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > perp.MaxBytes {
		return perp.Case{}, agent.ErrPolicy
	}
	item, err := readPerp(f)
	if err != nil {
		return perp.Case{}, err
	}
	// A newly initialized demo credential cannot authorize a real network.
	if item.Tenant != b.Tenant || item.Ref != b.Ref || b.Tenant == "demo" && item.Network != "simulation" {
		return perp.Case{}, agent.ErrPolicy
	}
	return item, nil
}
