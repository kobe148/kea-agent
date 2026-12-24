package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Build an isolated repository. Exercises immutable Git objects without
// relying on a working tree or a checkout of the Kea repository itself.
func TestSnapshotReadsOnlyThePinnedRegularBlob(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo, dir := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"HOME=" + dir, "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_CONFIG_GLOBAL=" + os.DevNull, "PATH=" + os.Getenv("PATH")}
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, raw, err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q")
	original := []byte("package demo\n// committed\n")
	path := filepath.Join(repo, "review.go")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("review.go", filepath.Join(repo, "link.go")); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "review.go", "link.go")
	git("-c", "user.name=fixture", "-c", "user.email=fixture@local", "commit", "-qm", "test snapshot")
	commit := git("rev-parse", "HEAD")
	// A project-local tool must never intercept the snapshot subprocess.
	shadow := t.TempDir()
	if err := os.WriteFile(filepath.Join(shadow, "git"), []byte("#!/bin/sh\nexit 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	originalGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	expected := git("rev-parse", "HEAD:review.go")
	t.Setenv("PATH", shadow+string(os.PathListSeparator)+filepath.Dir(originalGit))
	local := []byte("package demo\n// private draft\n")
	if err := os.WriteFile(path, local, 0600); err != nil {
		t.Fatal(err)
	}
	stage := func(id, path, name string) error {
		return snapshot(t.Context(), []string{"-repo", repo, "-commit", id, "-path", path, "-name", name, "-dir", dir}, func(v any) error {
			result := v.(map[string]any)
			if result["blob"] != expected || result["commit"] != commit || result["bytes"] != len(original) {
				t.Fatal(result)
			}
			return nil
		})
	}
	if err := stage(commit, "review.go", "copy.go"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][3]string{{"HEAD", "review.go", "new.go"}, {commit, "review.go", "copy.go"}, {commit, "link.go", "new.go"},
		{commit, "review.go", "../outside.go"}, {commit, "../review.go", "new.go"}, {commit, "*.go", "new.go"}} {
		if err := stage(tc[0], tc[1], tc[2]); err == nil {
			t.Fatal(tc)
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, "artifacts", "copy.go"))
	if err != nil || !bytes.Equal(body, original) {
		t.Fatal("wrong artifact", err)
	}
	body, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(body, local) {
		t.Fatal("worktree changed", err)
	}
}
