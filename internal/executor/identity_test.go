//go:build linux || darwin

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

func TestRecheckManagedIdentityAndBinary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, change := range []string{"binary-mode", "auth-mode", "tenant-link", "home-replaced", "auth-link"} {
		t.Run(change, func(t *testing.T) {
			cli := fakeCLI(t, "codex", "exit 2")
			base := filepath.Join(t.TempDir(), "identities")
			tenant := filepath.Join(base, "demo")
			home := filepath.Join(tenant, "review")
			auth := filepath.Join(home, "auth.json")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			create := func() { must(os.MkdirAll(home, 0700)); must(os.WriteFile(auth, []byte("{}"), 0600)) }
			create()
			c, err := NewCLI("codex", cli.path, "", home)
			must(err)
			switch change {
			case "binary-mode":
				must(os.Chmod(c.path, 0770))
			case "auth-mode":
				must(os.Chmod(auth, 0644))
			case "tenant-link":
				must(os.Rename(tenant, tenant+"-old"))
				must(os.Symlink(tenant+"-old", tenant))
			case "home-replaced":
				must(os.Rename(home, home+"-old"))
				create()
			case "auth-link":
				must(os.Rename(auth, auth+".old"))
				must(os.Symlink("auth.json.old", auth))
			}
			if change != "home-replaced" {
				if _, err = NewCLI("codex", c.path, "", home); !errors.Is(err, agent.ErrPolicy) {
					t.Fatal("unsafe start", err)
				}
			}
			session, err := c.Start(ctx, workdir(t), []byte("package example"))
			if session != nil {
				session.Cancel()
				_, _ = session.Wait()
			}
			if !errors.Is(err, agent.ErrChanged) {
				t.Fatal("changed binding accepted", err)
			}
		})
	}
}
