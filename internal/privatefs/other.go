//go:build !unix

package privatefs

import "os"

// The service targets Unix. Other platforms can still build the offline
// tools, but cannot satisfy the service's link and mode checks.
const readFlags = 0

func singleLink(os.FileInfo) bool { return false }
