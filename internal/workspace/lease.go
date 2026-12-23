// Package workspace owns disposable, private directories for trusted agents.
// Directory isolation avoids accidental cross-task writes. It is not an OS
// sandbox, a network policy or permission to evaluate untrusted code.
package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/kobe148/kea-agent/agent"
)

var runID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Lease struct {
	parent *os.Root
	dir    string
	name   string
	info   os.FileInfo
}

// Acquire uses the server's UUID, never a branch, filename or model input.
// A stale directory from a crashed attempt cannot be reused or overwritten.
func Acquire(base, id string) (*Lease, error) {
	if !runID.MatchString(id) || !filepath.IsAbs(base) {
		return nil, agent.ErrPolicy
	}
	if err := os.Mkdir(base, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, agent.ErrUnavailable
	}
	st, err := os.Lstat(base)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, agent.ErrPolicy
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, agent.ErrUnavailable
	}
	name := "job-" + id
	if err = root.Mkdir(name, 0700); err != nil {
		root.Close()
		return nil, agent.ErrUnavailable
	}
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		root.Close()
		return nil, agent.ErrPolicy
	}
	return &Lease{parent: root, dir: filepath.Join(base, name), name: name, info: info}, nil
}

func (l *Lease) Dir() string { return l.dir }

// Release only follows a confirmed failure to start or an observed Wait.
// If an operator replaced the directory while the worker was active, keep
// the replacement intact for inspection instead of deleting unknown data.
func (l *Lease) Release() error {
	defer l.parent.Close()
	info, err := l.parent.Lstat(l.name)
	if err != nil || !os.SameFile(info, l.info) || l.parent.RemoveAll(l.name) != nil {
		return agent.ErrUnavailable
	}
	return nil
}
