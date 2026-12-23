//go:build linux || darwin

package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/executor"
	"github.com/kobe148/kea-agent/skills"
)

func reviewLabFor(t *testing.T, script string) (*lab, string, agent.Input) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "stub")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat >/dev/null\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	cli, err := executor.NewCLI("codex", bin, "synthetic-key", "")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "jobs")
	b, err := executor.Bundle(root, []executor.Binding{{Tenant: "demo", Ref: "sample", Provider: cli,
		Timeout: 3 * time.Second, Source: []byte("package sample // private source")}})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := skills.Catalog(nil, b, skills.Reconcile(skills.SampleAmounts))
	if err != nil {
		t.Fatal(err)
	}
	return withRegistry(t, reg, []Resource{{executor.Skill, "sample"}, {executor.Skill, "unconfigured"}, {"reconcile", "order-42"}}), root, agent.Input{Skill: executor.Skill, Ref: "sample"}
}

func TestDelegatedReviewCanReplayWhenDisabled(t *testing.T) {
	l, root, in := reviewLabFor(t, `echo '{"verdict":"clear","finding":"none"}'`)
	ctx := t.Context()
	if _, _, err := l.s.Submit(ctx, l.p, "missing", agent.Input{Skill: executor.Skill, Ref: "unconfigured"}); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	free := in
	free.Question = "arbitrary"
	if _, _, err := l.s.Submit(ctx, l.p, "free", free); !errors.Is(err, agent.ErrInput) {
		t.Fatal(err)
	}
	r := l.submit(t, "review", in)
	if l.drain(t) != 1 {
		t.Fatal("duplicate dispatch")
	}
	r = l.get(t, r.Task.ID)
	if r.Process.State != "exited" || r.Process.Workspace != "released" || r.Next.Reason != "advisory_clear" || r.Units != 9 {
		t.Fatal(r)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	tr, err := l.s.Replay(ctx, l.p, r.Task.ID)
	if err != nil || tr.Meter.Delegations != 1 || tr.Meter.Attempts != 0 {
		t.Fatal(tr, err)
	}
	raw, _ := encode(r)
	if strings.Contains(string(raw), "private source") || strings.Contains(string(raw), "synthetic-key") {
		t.Fatal("secret persisted")
	}
	disabled, err := executor.Bundle("", nil)
	if err != nil {
		t.Fatal(err)
	}
	l.s.engine.Registry, err = skills.Catalog(nil, disabled)
	if err != nil {
		t.Fatal(err)
	}
	if retired := l.get(t, r.Task.ID); !retired.SourceChanged || retired.Next.Reason != r.Next.Reason {
		t.Fatal(retired)
	}
	if _, _, err = l.s.Submit(ctx, l.p, "second", in); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
}

func TestCrashedDispatchIsNeverResent(t *testing.T) {
	l, _, in := reviewLabFor(t, "exit 1")
	ctx := t.Context()
	r := l.submit(t, "once", in)
	held, ok, err := l.s.claim(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	for _, event := range []string{"allocating", "launching", "running"} {
		if err := l.s.observe(ctx, held, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.s.observe(ctx, held, "released"); !errors.Is(err, ErrConflict) {
		t.Fatal("early release", err)
	}
	l.s.now = func() time.Time { return time.UnixMilli(held.leaseUntil + 1) }
	if l.drain(t) != 1 {
		t.Fatal("reissued external work")
	}
	after := l.get(t, r.Task.ID)
	if after.Attempts != 1 || after.Process.State != "unknown" || after.Process.Workspace != "allocated" ||
		after.Next.Reason != "external_outcome_unknown" {
		t.Fatal(after)
	}
	if err := l.s.observe(ctx, held, "exited"); err != nil {
		t.Fatal(err)
	}
	if err := l.s.observe(ctx, held, "released"); err != nil {
		t.Fatal(err)
	}
	later := l.get(t, r.Task.ID)
	if later.Process.State != "exited" || later.Next.Reason != after.Next.Reason || later.Version != after.Version {
		t.Fatal(later)
	}
}

func TestEarlyDenialReleasesUnusedReservation(t *testing.T) {
	l, _, in := reviewLabFor(t, "exit 2")
	l.s.engine.Gate = func(context.Context, agent.Query) error { return agent.ErrDenied }
	first := l.submit(t, "first", in)
	l.submit(t, "second", in)
	if l.drain(t) != 2 {
		t.Fatal("leaked reservation")
	}
	got := l.get(t, first.Task.ID)
	if got.Process.State != "not_started" || got.Next.Reason != "access_denied" {
		t.Fatal(got)
	}
}

func TestUnknownExternalHoldsSlotButDoesNotBlockNative(t *testing.T) {
	l, _, in := reviewLabFor(t, `echo '{"verdict":"clear","finding":"none"}'`)
	ctx := t.Context()
	first := l.submit(t, "first", in)
	held, ok, err := l.s.claim(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err = l.s.ConfirmExit(ctx, first.Task.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("allowed live confirmation", err)
	}
	if _, err = l.s.Cancel(ctx, l.p, first.Task.ID, first.Version); err != nil {
		t.Fatal(err)
	}
	second := l.submit(t, "second", in)
	native := l.submit(t, "native", full())
	if got := l.drain(t); got != 3 {
		t.Fatal("busy provider consumed native capacity", got)
	}
	if l.get(t, native.Task.ID).Next.Status != agent.Done || l.get(t, second.Task.ID).Attempts != 0 {
		t.Fatal("slot bypass")
	}
	if err = l.s.ConfirmExit(ctx, first.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err = l.s.ConfirmExit(ctx, first.Task.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = l.s.observe(ctx, held, "launching"); !errors.Is(err, ErrLease) {
		t.Fatal("late worker", err)
	}
	if got := l.drain(t); got != 1 || l.get(t, second.Task.ID).Next.Status != agent.Done {
		t.Fatal("slot not released", got)
	}
	if got := l.get(t, first.Task.ID); got.Process.State != "operator_confirmed" || got.Next.Status != agent.Cancelled {
		t.Fatal(got)
	}
}

func TestCancelExternalFromOtherHandle(t *testing.T) {
	l, root, in := reviewLabFor(t, "sleep 20")
	ctx := t.Context()
	other, err := Open(ctx, l.path, l.a, l.s.engine)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	r := l.submit(t, "cancel", in)
	done := make(chan error, 1)
	go func() { _, err := l.s.WorkOne(ctx); done <- err }()
	for until := time.Now().Add(2 * time.Second); ; {
		observed := l.get(t, r.Task.ID)
		if observed.Process.State == "running" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("no live process", observed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := other.Cancel(ctx, l.p, r.Task.ID, r.Version); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel was not forwarded to process group")
	}
	got := l.get(t, r.Task.ID)
	if got.Process.State != "exited" || got.Process.Workspace != "released" || got.Next.Status != agent.Cancelled || len(got.Task.Steps) != 0 {
		t.Fatal(got)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
