package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/control"
	"github.com/kobe148/kea-agent/internal/orchestration"
	"github.com/kobe148/kea-agent/perp"
	"github.com/kobe148/kea-agent/skills"
)

// The conservative template gates all financial conclusions on the same
// export and reconciled views. Timing remains useful during a data gap.
// It is a dependency policy, never a way to bypass a skill's own validation.
func perpWorkflow(ref, window string) orchestration.Spec {
	var spec orchestration.Spec
	for _, name := range []string{"quality", "latency", "reconcile", "position", "trader", "risk"} {
		t := orchestration.Task{Name: name, Input: agent.Input{Skill: "perp_" + name, Ref: ref, Window: window}}
		switch name {
		case "reconcile":
			t.Needs = []string{"quality"}
		case "position", "trader", "risk":
			t.Needs = []string{"reconcile"}
		}
		spec.Tasks = append(spec.Tasks, t)
	}
	return spec
}

// Only an explicit opt-in on a new example directory expands the original
// demo grants. Never rewrite existing access files during an upgrade.
func addWorkflowExamples(owner *control.Account) {
	for _, ref := range []string{"case-42", "settled", "gap"} {
		for _, t := range perpWorkflow(ref, exampleWindow).Tasks {
			r := control.Resource{Skill: t.Input.Skill, Ref: ref}
			if !slices.Contains(owner.Read, r) {
				owner.Read = append(owner.Read, r)
			}
		}
	}
}

// runWorkflow exercises a real SQLite queue in a disposable private directory.
// It cannot read service config, start a remote agent or use a saved account.
// -spec only renders the matching API request for an authorized service.
func runWorkflow(ctx context.Context, args []string, stdin io.Reader, write func(any) error) error {
	f := flag.NewFlagSet("workflow", flag.ContinueOnError)
	example := f.String("example", "case-42", "synthetic investigation, e.g. gap, case-42, settled")
	file := f.String("file", "", "one normalized Perp export or - for stdin")
	specOnly := f.Bool("spec", false, "print the workflow request without executing it")
	strict := f.Bool("strict", false, "fail on a non-passing investigation")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	used := make(map[string]bool)
	f.Visit(func(v *flag.Flag) { used[v.Name] = true })
	if f.NArg() != 0 || used["file"] && (*file == "" || used["example"]) || *strict && *specOnly {
		return agent.ErrInput
	}
	item, mode, err := selectPerp(*file, *example, stdin)
	if err != nil {
		return err
	}
	spec := perpWorkflow(item.Ref, item.Window)
	if *specOnly {
		return write(spec)
	}
	bundles, err := skills.Perpetuals([]perp.Case{item})
	if err != nil {
		return err
	}
	token := rand.Text()
	owner := control.Account{Owner: agent.Owner{Tenant: item.Tenant, Actor: "offline"}, TokenHash: control.TokenHash(token)}
	for i, b := range bundles {
		bundles[i].Skill.DataMode = mode
		owner.Read = append(owner.Read, control.Resource{Skill: b.Skill.Name, Ref: item.Ref})
	}
	registry, err := skills.Catalog(nil, bundles...)
	if err != nil {
		return err
	}
	access := new(control.Access)
	if err = access.Replace([]control.Account{owner}); err != nil {
		return err
	}
	p, err := access.Authenticate(token)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "kea-workflow-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	s, err := control.Open(ctx, filepath.Join(dir, "queue.sqlite"), access, agent.Engine{Registry: registry})
	if err != nil {
		return err
	}
	defer s.Close()
	w, _, err := s.SubmitWorkflow(ctx, p, "offline", spec)
	if err != nil {
		return err
	}
	for {
		found, err := s.WorkOne(ctx)
		if err != nil {
			return err
		}
		if !found {
			break
		}
	}
	w, err = s.GetWorkflow(ctx, p, w.ID)
	if err != nil {
		return err
	}
	if err = write(w); err != nil {
		return err
	}
	if *strict && w.Status != "done" {
		return errReview
	}
	return nil
}
