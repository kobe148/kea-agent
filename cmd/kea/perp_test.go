package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/perp"
)

func TestPerpLocalOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("runtime.local.json", []byte("not config"), 0600); err != nil {
		t.Fatal(err)
	}
	exercise := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := investigate(t.Context(), args, bytes.NewReader(perp.Template()), &out)
		return out.String(), err
	}
	template, err := exercise("-template")
	if err != nil || template != string(perp.Template()) {
		t.Fatal(err)
	}
	if err = os.WriteFile("input.json", []byte(template), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := exercise("-file", "-", "-json")
	var report brief
	if err != nil || json.Unmarshal([]byte(first), &report) != nil || !report.Review || len(report.Results) != 6 ||
		report.Mode != "export" || report.Network != "simulation" || report.Results[1].Reason != "missing_entry" ||
		report.Results[1].Evidence[2].Values["id"] != "U1" || strings.Contains(first, "sample-a") ||
		strings.Contains(first, "F1.fee") {
		t.Fatalf("unexpected output, err=%v", err)
	}
	again, err := exercise("-file", "input.json", "-strict", "-json")
	if !errors.Is(err, errReview) || again != first {
		t.Fatal("changed report or silent review", err)
	}
	text, err := exercise()
	if err != nil || strings.Count(text, "missing_entry") != 1 || !strings.Contains(text, "perp_risk") || !strings.Contains(text, "1460 ms") {
		t.Fatal(text, err)
	}
	text, err = exercise("-example", "settled", "-skill", "perp_trader", "-strict")
	if err != nil || !strings.Contains(text, "296.54") || strings.Contains(text, "perp_risk") {
		t.Fatal(text, err)
	}
	for _, args := range [][]string{{"-file", "missing"}, {"-file", ""}, {"-file", "-", "-example", "settled"},
		{"-example", "other"}, {"-skill", "reconcile"}, {"-skill", ""}, {"-template", "-json"}, {"extra"}} {
		if s, err := exercise(args...); err == nil || s != "" {
			t.Fatal("unexpected example fallback", args)
		}
	}
	for _, bad := range []string{"", "null", "secret-marker", strings.Repeat(" ", perp.MaxBytes+1)} {
		var out bytes.Buffer
		if err := investigate(t.Context(), []string{"-file", "-"}, strings.NewReader(bad), &out); !errors.Is(err, perp.ErrFormat) || out.Len() != 0 || strings.Contains(err.Error(), "secret-marker") {
			t.Fatal("unsafe error", err)
		}
	}
}

func TestPerpFileIsolation(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "artifacts")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, raw []byte, perm os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(base, name), raw, perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(base, name), perm); err != nil {
			t.Fatal(err)
		}
	}
	raw := perp.Template()
	write("ok.json", raw, 0600)
	write("public.json", raw, 0644)
	write("invalid.json", []byte("null"), 0600)
	write("huge.json", make([]byte, perp.MaxBytes+1), 0600)
	write("real.json", bytes.ReplaceAll(raw, []byte("simulation"), []byte("hyperliquid-mainnet")), 0600)
	if err := os.Symlink("ok.json", filepath.Join(base, "link.json")); err != nil {
		t.Fatal(err)
	}
	b := FileBinding{Tenant: "demo", Ref: "case-42", Name: "ok.json"}
	bad := [][]FileBinding{{b, b}, slices.Repeat([]FileBinding{b}, 33),
		{{Name: b.Name, Ref: b.Ref, Tenant: "another"}}, {{Name: b.Name, Ref: "another", Tenant: b.Tenant}},
		{{Name: b.Name, Ref: b.Ref, Tenant: b.Tenant, Packages: []string{"x"}}}}
	for _, name := range []string{"../ok.json", "/ok.json", "other.txt", "link.json", "public.json", "absent.json", "invalid.json", "huge.json", "real.json"} {
		copy := b
		copy.Name = name
		bad = append(bad, []FileBinding{copy})
	}
	for i, bindings := range bad {
		writeConfig(t, dir, RuntimeConfig{Perp: bindings})
		if _, err := buildEngine(dir); err == nil {
			t.Fatal("invalid binding accepted", i)
		}
	}
	for _, bindings := range [][]FileBinding{{}, {b}} {
		writeConfig(t, dir, RuntimeConfig{Perp: bindings})
		e, err := buildEngine(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range []string{"case-42", "settled"} {
			task, err := e.Registry.Start("id", agent.Owner{Tenant: "demo", Actor: "auditor"}, agent.Input{Skill: "perp_reconcile", Ref: ref, Window: exampleWindow})
			if err != nil || task.DataMode != "export" {
				t.Fatal(err, task.DataMode)
			}
			result, err := e.Run(t.Context(), task, nil)
			if len(bindings) == 0 || ref != "case-42" {
				if !errors.Is(err, agent.ErrUnavailable) || len(result.Task.Steps) != 0 {
					t.Fatal("example leaked", err)
				}
			} else if err != nil || result.Next.Reason != "missing_entry" {
				t.Fatal(err, result.Next)
			}
		}
	}
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPerp(dir, []FileBinding{b}); err == nil {
		t.Fatal("unprotected directory accepted")
	}
}

// Compare the entire output so new fields cannot leak silently in the future.
func TestPerpCodesOnly(t *testing.T) {
	input := bytes.ReplaceAll(perp.Template(), []byte("U1"), []byte("restricted-label"))
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"-file", "-", "-skill", "perp_reconcile", "-codes"}, `{"data_mode":"export","checks":[{"skill":"perp_reconcile","status":"review","reason":"missing_entry"}]}`},
		{[]string{"scan", "-file", "../../perp/examples/blocks.jsonl", "-from", "101", "-to", "105", "-codes"}, `{"data_mode":"export","checks":[{"skill":"perp_scan","status":"done","reason":"frames_contiguous"}]}`},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		if err := investigate(t.Context(), tc.args, bytes.NewReader(input), &out); err != nil || out.String() != tc.want+"\n" {
			t.Fatal("unexpected disclosure or error", err)
		}
		out.Reset()
		if err := investigate(t.Context(), append(tc.args, "-json"), bytes.NewReader(input), &out); err == nil || out.Len() != 0 {
			t.Fatal("ambiguous report mode")
		}
	}
}
