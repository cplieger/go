//go:build darwin || dragonfly || freebsd || illumos || linux || openbsd

package filesafe

import (
	"errors"
	"runtime"
	"syscall"
)

// leafLinkErrno reports the errnos a no-follow open answers for a link at
// the name, the set Go's os package checks (os/eloop_other.go): ELOOP or
// EMLINK, and EINVAL on DragonFly.
func leafLinkErrno(err error) bool {
	errno, ok := errors.AsType[syscall.Errno](err)
	return ok && (errno == syscall.ELOOP || errno == syscall.EMLINK ||
		runtime.GOOS == "dragonfly" && errno == syscall.EINVAL)
}
