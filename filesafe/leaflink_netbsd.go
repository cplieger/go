package filesafe

import (
	"errors"
	"syscall"
)

// leafLinkErrno reports the errnos a no-follow open answers for a link at
// the name, the set Go's os package checks (os/eloop_netbsd.go): EFTYPE, and
// ELOOP or EMLINK.
func leafLinkErrno(err error) bool {
	errno, ok := errors.AsType[syscall.Errno](err)
	return ok && (errno == syscall.EFTYPE || errno == syscall.ELOOP || errno == syscall.EMLINK)
}
