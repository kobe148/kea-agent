package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"uuid"
)

func TestWorkspaceOwnership(t *testing.T) {
	base := filepath.Join(t.TempDir(), "jobs")
	id := uuid.NewV4().String()
	a, err := Acquire(base, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(base, id); err == nil {
		t.Fatal("reused workspace")
	}
	if _, err := Acquire(base, "../other"); err == nil {
		t.Fatal("escaped workspace")
	}
	b, err := Acquire(base, uuid.NewV4().String())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(b.Dir(), "owned"), []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(b.Dir(), filepath.Join(a.Dir(), "link")); err != nil {
		t.Fatal(err)
	}
	if err = a.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.Dir(), "owned")); err != nil {
		t.Fatal("removed sibling")
	}
	if err = os.Rename(b.Dir(), b.Dir()+".saved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(b.Dir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err = b.Release(); err == nil {
		t.Fatal("removed replacement")
	}
	if _, err = os.Stat(b.Dir()); err != nil {
		t.Fatal(err)
	}
}
