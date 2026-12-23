package main

import (
	"errors"
	"os"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestOfflineSkillDiscovery(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("runtime.local.json", []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	var result any
	lookup := func(args ...string) []skills.Summary {
		t.Helper()
		if err := listSkills(args, func(v any) error { result = v; return nil }); err != nil {
			t.Fatal(err)
		}
		return result.([]skills.Summary)
	}
	if len(lookup()) != 5 || len(lookup("-query", "missing-policy")) != 0 {
		t.Fatal("empty query or unmatched term")
	}
	if rows := lookup("-query", "页面 DOM", "-limit", "1"); len(rows) != 1 || rows[0].Name != "browser" {
		t.Fatal(rows)
	}
	if rows := lookup("-query", "reconcile", "-limit", "1"); len(rows) != 1 || rows[0].Name != "reconcile" {
		t.Fatal(rows)
	}
	engine, err := assemble("", RuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range engine.Registry.Skills() {
		rows := lookup("-query", name, "-limit", "1")
		if len(rows) != 1 || rows[0].Name != name {
			t.Fatal("missing manifest", name)
		}
		s := rows[0]
		if err := listSkills([]string{"-show", s.Name}, func(v any) error { result = v; return nil }); err != nil {
			t.Fatal(err)
		}
		m := result.(skills.Manifest)
		if m.Title != s.Title || m.Description != s.Description || len(m.Roles) == 0 {
			t.Fatal(m.Name)
		}
	}
	for _, args := range [][]string{{"-limit", "21"}, {"-limit", "0"}, {"-show", "../file"}, {"-show", "empty"}, {"-query", "abc", "-show", "redis"}} {
		if err := listSkills(args, func(any) error { t.Fatal("invalid query produced output"); return nil }); !errors.Is(err, agent.ErrInput) {
			t.Fatal(args, err)
		}
	}
}
