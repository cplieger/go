//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd || windows)

package sealed

import (
	"io/fs"

	"github.com/cplieger/go/filesafe"
)

// platformRefusal says why OpenKeyFile refuses this system: package syscall
// has no Flock on AIX or Solaris, so filesafe cannot take a lease there.
const platformRefusal = "this system has no flock(2) for the key file's lease"

// ownerModeErr is never reached: OpenKeyFile refuses this system first.
func ownerModeErr(p place, _ fs.FileInfo, _ error) error { return unsupportedErr(p.path) }

// unreadableErr is never reached: OpenKeyFile refuses this system first.
func unreadableErr(p place, _ fs.FileInfo, _ error) error { return unsupportedErr(p.path) }

// lockFileRefusal is never reached: OpenKeyFileReadOnly refuses this system
// first.
func lockFileRefusal(fs.FileInfo) error { return filesafe.ErrModeUnsupported }
