package control

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestPrivateSQLiteFiles(t *testing.T) {
	l := newLab(t, nil)
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		t.Run("linked"+suffix, func(t *testing.T) {
			dir, err := os.MkdirTemp(t.TempDir(), "state-")
			if err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(dir, "db")
			other := filepath.Join(dir, "other")
			if err = os.WriteFile(other, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(other, db+suffix); err != nil {
				t.Fatal(err)
			}
			s, err := Open(t.Context(), db, l.a, l.s.engine)
			if s != nil {
				_ = s.Close()
			}
			if !errors.Is(err, agent.ErrPolicy) {
				t.Errorf("linked path not rejected at preflight: %v", err)
			}
			if st, err := os.Stat(other); err != nil || st.Size() != 0 {
				t.Error("modified unrelated file", err)
			}
			if suffix != "" {
				if _, err := os.Lstat(db); !errors.Is(err, os.ErrNotExist) {
					t.Error("opened DB before checking sidecars", err)
				}
			}
		})
	}
}
