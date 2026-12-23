//go:build linux || darwin

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

// Test programs check the exact provider boundary without real credentials,
// network traffic or model consumption. Production never constructs a script.
func fakeCLI(t *testing.T, kind, script string) *CLI {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controlled agent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	c, err := NewCLI(kind, path, "synthetic-credential", "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func workdir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "job-")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBothProvidersRunInAnAllowlistedEnvironment(t *testing.T) {
	t.Setenv("PRIVATE_TEST_VALUE", "host")
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			client := fakeCLI(t, provider, `
test -z "${PRIVATE_TEST_VALUE-}"
test "$PWD" = "$HOME" || test "$(cd "$HOME" && pwd -P)" = "$(pwd -P)"
case "$*" in
  *synthetic-credential*|*exampleSecret*|*dangerously*|*bypassPermissions*) exit 21;;
esac
if [ "$1" = exec ]; then
  test "$CODEX_API_KEY" = synthetic-credential
  test -f verdict.schema.json
  case "$*" in *--ephemeral*--ignore-user-config*--sandbox\ read-only*--disable\ shell_tool*--output-schema*) ;; *) exit 22;; esac
else
  test "$ANTHROPIC_API_KEY" = synthetic-credential
  test "$1" = -p && test "$2" = --bare && test "$3" = --tools && test -z "$4"
  case "$*" in *--strict-mcp-config*--no-session-persistence*) ;; *) exit 23;; esac
fi
grep -q exampleSecret
echo '{"verdict":"review","finding":"concurrency"}'
`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			p, err := client.Start(ctx, workdir(t), []byte("package review // exampleSecret"))
			if err != nil {
				t.Fatal(err)
			}
			v, err := p.Wait()
			if err != nil || !v.Valid() || v.Finding != "concurrency" || p.Status() != "exited" {
				t.Fatal(v, err)
			}
			p.Cancel()
			if again, err := p.Wait(); err != nil || again != v {
				t.Fatal("non-idempotent wait", err)
			}
		})
	}
}

func TestRejectModelTextAndProcessFailures(t *testing.T) {
	for _, tc := range []struct {
		label, script string
		want          error
	}{
		{"conflict", `echo '{"verdict":"clear","finding":"other"}'`, agent.ErrEvidence},
		{"unknown", `echo '{"verdict":"clear","finding":"none","cmd":"ignored"}'`, agent.ErrEvidence},
		{"duplicate", `echo '{"verdict":"review","verdict":"clear","finding":"none"}'`, agent.ErrEvidence},
		{"trailing", `echo '{"verdict":"clear","finding":"none"} {}'`, agent.ErrEvidence},
		{"failed", `echo 'synthetic-credential' >&2; exit 17`, agent.ErrUnavailable},
		{"unbounded", `dd if=/dev/zero bs=16384 count=5`, agent.ErrLimit},
	} {
		t.Run(tc.label, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := fakeCLI(t, "claude", "cat >/dev/null\n"+tc.script)
			p, err := client.Start(ctx, workdir(t), []byte("package review"))
			if err != nil {
				t.Fatal(err)
			}
			if v, err := p.Wait(); !errors.Is(err, tc.want) || v != (Verdict{}) || strings.Contains(err.Error(), "credential") {
				t.Fatal(v, err)
			}
		})
	}
}

func TestWaitObservesGroupCancellationAndDeadline(t *testing.T) {
	for _, stop := range []bool{true, false} {
		cli := fakeCLI(t, "claude", "sleep 20 &\nwait\n")
		duration := 200 * time.Millisecond
		if stop {
			duration = 5 * time.Second
		}
		ctx, cancel := context.WithTimeout(t.Context(), duration)
		p, err := cli.Start(ctx, workdir(t), []byte("package review"))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if p.Status() != "running" {
			cancel()
			t.Fatal("unexpected early exit")
		}
		want := context.DeadlineExceeded
		if stop {
			p.Cancel()
			want = context.Canceled
		}
		start := time.Now()
		_, err = p.Wait()
		cancel()
		if !errors.Is(err, want) || p.Status() != "exited" || time.Since(start) > 2*time.Second {
			t.Fatal(err, p.Status())
		}
	}
}

func TestNoAmbientAuthOrChangingBinary(t *testing.T) {
	cli := fakeCLI(t, "codex", "exit 0")
	for _, p := range [][4]string{
		{"other", cli.path, "key", ""}, {"codex", cli.path, "", ""}, {"codex", cli.path, "key", t.TempDir()},
		{"claude", cli.path, "", t.TempDir()}, {"codex", "relative", "key", ""},
	} {
		if _, err := NewCLI(p[0], p[1], p[2], p[3]); !errors.Is(err, agent.ErrPolicy) {
			t.Fatal(p, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := cli.Start(ctx, workdir(t), make([]byte, MaxSource+1)); !errors.Is(err, agent.ErrInput) {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli.path, []byte("replaced"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Start(ctx, workdir(t), []byte("package x")); !errors.Is(err, agent.ErrChanged) {
		t.Fatal(err)
	}
}
