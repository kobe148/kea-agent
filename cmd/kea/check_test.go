package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestPCCheck(t *testing.T) {
	// 21 samples exercise rounding up to rank 20. An outlier changes the
	// maximum, while a second outlier changes p95.
	makeRun := func(us int) pcRun {
		r := pcRun{Series: "fixture"}
		for i := range 21 {
			r.Samples = append(r.Samples, pcSample{Seq: i + 1, Matched: true, Latency: us})
		}
		r.Samples[0].Latency = 900_000
		return r
	}
	cases := []struct {
		name   string
		edit   func(*pcRun, *pcRun)
		reason string
	}{
		{"inclusive", func(*pcRun, *pcRun) {}, "within_target"},
		{"different batch", func(a, b *pcRun) { a.Series = "other" }, "series_mismatch"},
		{"missing from both", func(a, b *pcRun) { a.Samples = a.Samples[:20]; b.Samples = b.Samples[:20] }, "count_mismatch"},
		{"baseline reordered", func(a, b *pcRun) { a.Samples[1], a.Samples[2] = a.Samples[2], a.Samples[1] }, "sequence_mismatch"},
		{"duplicate", func(a, b *pcRun) { b.Samples[19].Seq = 19 }, "sequence_mismatch"},
		{"stale value", func(a, b *pcRun) { b.Samples[1].Matched = false }, "display_mismatch"},
		{"one microsecond over", func(a, b *pcRun) { b.Samples[1].Latency++ }, "p95_over_limit"},
		{"one microsecond short", func(a, b *pcRun) {
			for i := range a.Samples {
				a.Samples[i].Latency--
			}
		}, "gain_below_target"},
		{"invalid timing", func(a, b *pcRun) { b.Samples[0].Latency = 0 }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, b := makeRun(50_000), makeRun(30_000)
			tc.edit(&a, &b)
			raw, err := json.Marshal(map[string]pcRun{"baseline": a, "candidate": b})
			if err != nil {
				t.Fatal(err)
			}
			r, err := (pcTarget{"fixture", 21, 30, 20}).assess(raw)
			if tc.reason == "" {
				if !errors.Is(err, agent.ErrEvidence) {
					t.Fatalf("invalid time accepted: %v", err)
				}
				return
			}
			if err != nil || r.Reason != tc.reason || (r.Status == "pass") != (tc.reason == "within_target") {
				t.Fatalf("verdict %+v, %v", r, err)
			}
			if strings.HasSuffix(tc.reason, "mismatch") && (r.Gain != nil || r.Baseline != 0 || r.Candidate != 0) {
				t.Fatal("published percentiles for incomparable streams")
			}
		})
	}
}

func TestCheckGoOutputAndLimits(t *testing.T) {
	data := `{"Action":"start","Package":"example"}`
	args := []string{"go", "-packages", "example"}
	mustNotWrite := func(any) error { t.Fatal("should not issue a verdict"); return nil }
	for _, bad := range []string{"", "not json", data + strings.Repeat(" ", skills.MaxArtifactBytes), `{"Action":"start","Action":"pass","Package":"example"}`} {
		if check(t.Context(), args, strings.NewReader(bad), mustNotWrite) == nil {
			t.Fatal("invalid stream accepted")
		}
	}
	for _, badArgs := range [][]string{nil, {"go"}, {"go", "-packages", "example,example"}, {"ws", "-series", "a", "-count", "19", "-p95-ms", "2"}} {
		if check(t.Context(), badArgs, strings.NewReader(data), mustNotWrite) == nil {
			t.Fatal("invalid flags accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := check(ctx, args, strings.NewReader(data), mustNotWrite); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// A failed receipt writer is distinct from a completed, negative check.
	err := check(t.Context(), args, strings.NewReader(data), func(any) error { return io.ErrClosedPipe })
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
