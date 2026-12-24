//go:build linux || darwin

package privatefs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestPrivateDirectoryAndFiles(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "state-")
	if err != nil {
		t.Fatal(err)
	}
	root, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = Create(root, "token", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err = Create(root, "token", []byte("two")); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote file", err)
	}
	if data, err := ReadFile(root, "token", 3); err != nil || string(data) != "one" {
		t.Fatal("changed file", err)
	}
	if _, err = ReadFile(root, "token", 2); !errors.Is(err, agent.ErrPolicy) {
		t.Fatal("oversized file", err)
	}
	if err = syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(filepath.Join(dir, "token"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../outside", "sub/token", "pipe", "linked", "token"} {
		if _, err = ReadFile(root, name, 10); !errors.Is(err, agent.ErrPolicy) {
			t.Error(name, err)
		}
	}
	if err = os.Symlink("token", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pipe", "alias"} {
		if f, err := OpenExport(filepath.Join(dir, name)); !errors.Is(err, agent.ErrPolicy) {
			if f != nil {
				_ = f.Close()
			}
			t.Error("unsafe CLI export", name, err)
		}
	}
	if err = os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenDir(dir); !errors.Is(err, agent.ErrPolicy) {
		if r != nil {
			_ = r.Close()
		}
		t.Fatal("non-private root", err)
	}
}
