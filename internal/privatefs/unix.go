//go:build unix

package privatefs

import (
	"os"
	"syscall"
)

// Do not wait on a FIFO if an entry changes between Lstat and open.
const readFlags = syscall.O_NONBLOCK | syscall.O_NOFOLLOW

// A hard link could alias a private file outside this binding.
func singleLink(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
