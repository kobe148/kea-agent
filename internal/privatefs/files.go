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

// OpenExport opens the single file selected by a local CLI operator. A
// public export need not be private. Server bindings always use ReadFile.
// Size limits for streamed exports are enforced by the domain parser.
func OpenExport(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return openRegular(root, filepath.Base(path), false)
}

// Only the initial lookup may report an absent optional entry. Treat
// replacement, a dangling link or an open failure as a policy error.
func openRegular(root *os.Root, name string, private bool) (*os.File, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, agent.ErrPolicy
	}
	before, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err != nil || !before.Mode().IsRegular() || private && !Regular(before) {
		return nil, agent.ErrPolicy
	}
	f, err := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, agent.ErrPolicy
	}
	st, err := f.Stat()
	if err != nil || !os.SameFile(before, st) || !st.Mode().IsRegular() || private && !Regular(st) {
		_ = f.Close()
		return nil, agent.ErrPolicy
	}
	return f, nil
}

// ReadFile also caps bytes read after the size check, even if the file
// grows concurrently. All callers supply a fixed per-format limit.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	if limit <= 0 || limit > 1<<30 {
		return nil, agent.ErrPolicy
	}
	f, err := openRegular(root, name, true)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() > limit {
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
