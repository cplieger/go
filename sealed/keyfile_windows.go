package sealed

import (
	"io/fs"

	"github.com/cplieger/go/filesafe"
)

// platformRefusal says why OpenKeyFile refuses this system: access here is
// an ACL, and filesafe answers ErrModeUnsupported for every mode it would
// set or check.
const platformRefusal = "Windows has no file owner or mode filesafe can check"

// ownerModeErr is never reached: OpenKeyFile refuses this system first.
func ownerModeErr(p place, _ fs.FileInfo, _ error) error { return unsupportedErr(p.path) }

// unreadableErr is never reached: OpenKeyFile refuses this system first.
func unreadableErr(p place, _ fs.FileInfo, _ error) error { return unsupportedErr(p.path) }

// lockFileRefusal is never reached: OpenKeyFileReadOnly refuses this system
// first.
func lockFileRefusal(fs.FileInfo) error { return filesafe.ErrModeUnsupported }
