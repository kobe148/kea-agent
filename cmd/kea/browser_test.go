package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
)

func TestBrowserGrantIsExplicit(t *testing.T) {
	for _, site := range []string{"", "portal.example", "*.example", "local-tab", "https://portal.example/"} {
		dir := filepath.Join(t.TempDir(), "new")
		err := run(t.Context(), []string{"init", "-dir", dir, "-browser-site", site})
		if site != "" && site != "portal.example" {
			if !errors.Is(err, agent.ErrInput) {
				t.Fatal(site, err)
			}
			if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("created invalid directory")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var accounts []control.Account
		if err = readPrivate(filepath.Join(dir, accessName), &accounts); err != nil {
			t.Fatal(err)
		}
		var seen int
		for i, a := range accounts {
			for _, g := range a.Read {
				if g.Skill != "browser" {
					continue
				}
				seen++
				if i != 0 || site == "" || g.Ref != site {
					t.Fatalf("unexpected grant %+v", g)
				}
			}
		}
		if site != "" && seen != 1 {
			t.Fatal("missing site")
		}
	}
}
