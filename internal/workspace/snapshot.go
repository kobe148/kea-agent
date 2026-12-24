package workspace

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/privatefs"
)

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Snapshot reads one regular .go blob from a local, trusted repository.
// It never checks out a branch, evaluates filters, follows a symlink, opens
// a submodule, walks uncommitted files or lazily fetches missing objects.
func Snapshot(ctx context.Context, repo, commit, path string, limit int) ([]byte, string, error) {
	if !filepath.IsAbs(repo) || !objectID.MatchString(commit) || !fs.ValidPath(path) ||
		!strings.HasSuffix(path, ".go") || len(path) > 512 || strings.ContainsAny(path, "\\\r\n\t\x00") || limit < 1 || limit > 1<<20 {
		return nil, "", agent.ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	kind, err := gitObject(ctx, repo, 64, "cat-file", "-t", commit)
	if err != nil || string(kind) != "commit\n" {
		return nil, "", agent.ErrInput
	}
	line, err := gitObject(ctx, repo, 1024, "ls-tree", "--full-tree", "-z", commit, "--", path)
	if err != nil {
		return nil, "", err
	}
	metadata, name, ok := strings.Cut(string(line), "\t")
	fields := strings.Fields(metadata)
	if !ok || name != path+"\x00" || len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755") ||
		fields[1] != "blob" || !objectID.MatchString(fields[2]) {
		return nil, "", agent.ErrInput
	}
	blob := fields[2]
	size, err := gitObject(ctx, repo, 64, "cat-file", "-s", blob)
	if err != nil {
		return nil, "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(size)))
	if err != nil || n < 1 || n > limit {
		return nil, "", agent.ErrLimit
	}
	content, err := gitObject(ctx, repo, n, "cat-file", "blob", blob)
	if err != nil || len(content) != n {
		return nil, "", agent.ErrEvidence
	}
	return content, blob, nil
}

// Git is resolved before a child environment takes effect. Restrict
// lookup to trusted installation paths, even if the parent shell adds
// a checkout or a temporary tools directory to the front of PATH.
func gitBinary() string {
	for _, path := range []string{"/opt/homebrew/bin/git", "/usr/local/bin/git", "/usr/bin/git", "/bin/git"} {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if st, err := os.Lstat(real); err == nil && privatefs.Executable(st) {
			return real
		}
	}
	return ""
}

// No repository command ever runs inside an HTTP handler. All arguments are
// literal, fixed by this helper or validated above. A size check before
// cat-file prevents materializing a huge blob. Limit the pipe as well.
func gitObject(ctx context.Context, repo string, maxBytes int, operation ...string) ([]byte, error) {
	args := []string{"--no-lazy-fetch", "--no-optional-locks", "--no-replace-objects", "--literal-pathspecs", "-C", repo}
	path := gitBinary()
	if path == "" {
		return nil, agent.ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, path, append(args, operation...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, agent.ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(stdout, int64(maxBytes+1)))
	if err != nil || len(raw) > maxBytes {
		_ = stdout.Close()
	}
	if cmd.Wait() != nil || err != nil || len(raw) > maxBytes || bytes.IndexByte(raw, 0) >= 0 && operation[0] != "ls-tree" {
		return nil, agent.ErrUnavailable
	}
	return raw, nil
}
