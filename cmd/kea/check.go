package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

// check reads a single finite export. Expected coverage and thresholds come
// from the operator, never from the same input that claims the checks passed.
// It neither executes the subject nor opens a configuration or model client.
func check(ctx context.Context, args []string, in io.Reader, write func(any) error) error {
	if len(args) == 0 {
		return errors.New("usage: kea check ws -h | go -h")
	}
	f := flag.NewFlagSet("check "+args[0], flag.ContinueOnError)
	var packages string
	var target pcTarget
	switch args[0] {
	case "ws":
		f.StringVar(&target.series, "series", "", "expected replay series ID")
		f.IntVar(&target.count, "count", 0, "expected messages per version (20..2000)")
		f.IntVar(&target.limitMS, "p95-ms", 0, "maximum candidate p95 in ms (1..60000)")
		f.IntVar(&target.gainMS, "gain-ms", 0, "minimum p95 improvement in ms (0..60000)")
	case "go":
		f.StringVar(&packages, "packages", "", "required comma-separated package import paths")
	default:
		return agent.ErrInput
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || args[0] == "go" && packages == "" || args[0] == "ws" && !target.valid() {
		return agent.ErrInput
	}

	// An extra byte distinguishes a report exactly at the bound from a
	// truncated report with a syntactically valid prefix.
	data, err := io.ReadAll(io.LimitReader(in, skills.MaxArtifactBytes+1))
	if err != nil || len(data) == 0 || len(data) > skills.MaxArtifactBytes {
		return agent.ErrInput
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var result checkResult
	if args[0] == "go" {
		result, err = checkGoReport(ctx, data, strings.Split(packages, ","))
	} else {
		result, err = target.assess(data)
	}
	if err != nil {
		return err
	}
	if err := write(result); err != nil {
		return err
	}
	if result.Status != "pass" {
		return errCheckReview
	}
	return nil
}

var errCheckReview = errors.New("check: review required")

// Only fixed codes and numeric summaries may leave the command. Test output,
// user identifiers and browser payloads have no place in a handoff receipt.
type checkResult struct {
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Baseline  int    `json:"baseline_p95_us,omitzero"`
	Candidate int    `json:"candidate_p95_us,omitzero"`
	Gain      *int   `json:"gain_us,omitzero"`
}

// Use the same receipt validation and policy as the service, with exactly
// one in-memory artifact. A missing package must still count as incomplete.
func checkGoReport(ctx context.Context, data []byte, packages []string) (checkResult, error) {
	bundle, err := skills.Delivery([]skills.Artifact{{Tenant: "local", Ref: "ci", Name: "test.ndjson", Data: data, Packages: packages}})
	if err != nil {
		return checkResult{}, err
	}
	reg, err := skills.Catalog(nil, bundle)
	if err != nil {
		return checkResult{}, err
	}
	task, err := reg.Start("check", agent.Owner{Tenant: "local", Actor: "cli"}, agent.Input{Skill: "delivery", Ref: "ci"})
	if err != nil {
		return checkResult{}, err
	}
	run, err := (agent.Engine{Registry: reg}).Run(ctx, task, nil)
	if err != nil {
		return checkResult{}, err
	}
	result := checkResult{Status: "review", Reason: run.Next.Reason}
	if run.Next.Status == agent.Done && run.Next.Reason == "tests_passed" {
		result.Status = "pass"
	}
	return result, nil
}

type pcTarget struct {
	series                 string
	count, limitMS, gainMS int
}

var seriesID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func (p pcTarget) valid() bool {
	return seriesID.MatchString(p.series) && p.count >= 20 && p.count <= 2000 &&
		p.limitMS > 0 && p.limitMS <= 60000 && p.gainMS >= 0 && p.gainMS <= 60000
}

type pcRun struct {
	Series  string     `json:"series"`
	Samples []pcSample `json:"samples"`
}

type pcSample struct {
	Seq     int  `json:"seq"`
	Matched bool `json:"matched"`
	Latency int  `json:"latency_us"`
}

// Validate both streams before publishing ANY latency. Sorting only the
// durations, after sequence checks, preserves evidence of duplicates or gaps.
func (p pcTarget) assess(data []byte) (checkResult, error) {
	var pair struct {
		Baseline  pcRun `json:"baseline"`
		Candidate pcRun `json:"candidate"`
	}
	if err := json.Unmarshal(data, &pair, json.RejectUnknownMembers(true)); err != nil {
		return checkResult{}, agent.ErrEvidence
	}
	for _, run := range []pcRun{pair.Baseline, pair.Candidate} {
		if run.Series != p.series {
			return checkResult{Status: "review", Reason: "series_mismatch"}, nil
		}
		if len(run.Samples) != p.count {
			return checkResult{Status: "review", Reason: "count_mismatch"}, nil
		}
		for i, sample := range run.Samples {
			if sample.Seq != i+1 {
				return checkResult{Status: "review", Reason: "sequence_mismatch"}, nil
			}
			if !sample.Matched {
				return checkResult{Status: "review", Reason: "display_mismatch"}, nil
			}
			if sample.Latency < 1 || sample.Latency > 60_000_000 {
				return checkResult{}, agent.ErrEvidence
			}
		}
	}
	old, current := pair.Baseline.p95(), pair.Candidate.p95()
	gain := old - current
	result := checkResult{Baseline: old, Candidate: current, Gain: &gain, Status: "review"}
	switch {
	case current > p.limitMS*1000:
		result.Reason = "p95_over_limit"
	case gain < p.gainMS*1000:
		result.Reason = "gain_below_target"
	default:
		result.Status, result.Reason = "pass", "within_target"
	}
	return result, nil
}

// Nearest rank ceil(0.95*N), with N bounded by the separately supplied count.
// Compare microseconds directly so rounding never promotes a near miss.
func (run pcRun) p95() int {
	times := make([]int, len(run.Samples))
	for i, v := range run.Samples {
		times[i] = v.Latency
	}
	slices.Sort(times)
	return times[(95*len(times)+99)/100-1]
}
