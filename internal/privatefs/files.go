// Package privatefs checks Kea's operator-managed state. Ancestors must
// already be trusted. Permission bits cannot isolate a hostile process
// running under the service's own OS identity.
package privatefs

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/kobe148/kea-agent/agent"
)

// OpenDir rejects a link in the final component, including a path with a
// trailing slash. Check the opened directory too, before using its handle.
func OpenDir(path string) (*os.Root, error) {
	path = filepath.Clean(path)
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() || before.Mode().Perm()&0077 != 0 {
		return nil, agent.ErrPolicy
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, agent.ErrPolicy
	}
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(before, st) || st.Mode().Perm()&0077 != 0 {
		_ = root.Close()
		return nil, agent.ErrPolicy
	}
	return root, nil
}

// Regular is also used to preflight SQLite sidecars before the driver
// opens them by name. Always pass the result of Lstat or descriptor Stat.
func Regular(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && singleLink(info)
}

// Executable checks a resolved filename, not its install provenance.
// Only use in operator-controlled install locations. Reject set-ID files
// and binaries that another user or group could modify.
func Executable(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	mode := info.Mode()
	return mode.IsRegular() && mode.Perm()&0111 != 0 && mode&(0022|os.ModeSetuid|os.ModeSetgid) == 0
}

// ReadFile accepts exactly one existing private file. Only the first lookup
// can indicate an absent optional file. A failed open after lookup is a
// policy error, so a replacement race cannot switch a service to demo data.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || limit <= 0 || limit > 1<<30 {
		return nil, agent.ErrPolicy
	}
	before, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err != nil || !Regular(before) || before.Size() > limit {
		return nil, agent.ErrPolicy
	}
	f, err := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, agent.ErrPolicy
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !Regular(st) || !os.SameFile(before, st) || st.Size() > limit {
		return nil, agent.ErrPolicy
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, agent.ErrPolicy
	}
	return data, nil
}

// Create never overwrites an existing token, file or symbolic link. A
// partial initialization is left for the operator to inspect, never reused.
func Create(root *os.Root, name string, data []byte) error {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return agent.ErrPolicy
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
