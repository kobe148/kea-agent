package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

// Even an optional config may be absent only when the directory entry
// really is missing. A dangling link must never enable the demo defaults.
func TestPrivateConfigBoundary(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "state-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runtime.local.json")
	var cfg RuntimeConfig
	if err = readPrivate(path, &cfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "other.json")
	if err = os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
	if err = readPrivate(path, &cfg); !errors.Is(err, agent.ErrPolicy) {
		t.Error("dangling link accepted", err)
	}
	if err = os.WriteFile(real, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = readPrivate(path, &cfg); !errors.Is(err, agent.ErrPolicy) {
		t.Error("followed link", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err = os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if err = readPrivate(filepath.Join(alias, "other.json"), &cfg); !errors.Is(err, agent.ErrPolicy) {
		t.Error("followed directory link", err)
	}
	if err = readPrivate(real, &cfg); err != nil {
		t.Fatal("regular file rejected", err)
	}
}

func TestAllBoundArtifactsRequirePrivateFiles(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "artifacts")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "source.go")
	if err := os.WriteFile(path, []byte("package example"), 0600); err != nil {
		t.Fatal(err)
	}
	load := func(d, name string) error {
		_, err := loadArtifacts(d, ".go", []FileBinding{{Name: name}})
		return err
	}
	if err := load(dir, "source.go"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source.go", filepath.Join(root, "alias.go")); err != nil {
		t.Fatal(err)
	}
	if err := load(dir, "alias.go"); !errors.Is(err, agent.ErrPolicy) {
		t.Error("followed in-root link", err)
	}
	other := t.TempDir()
	if err := os.Symlink(root, filepath.Join(other, "artifacts")); err != nil {
		t.Fatal(err)
	}
	if err := load(other, "source.go"); !errors.Is(err, agent.ErrPolicy) {
		t.Error("followed directory link", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := load(dir, "source.go"); !errors.Is(err, agent.ErrPolicy) {
		t.Error("public file accepted", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := load(dir, "source.go"); !errors.Is(err, agent.ErrPolicy) {
		t.Error("public directory accepted", err)
	}
}
