//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// platformRefusal is empty: these systems have file owners, modes and the
// flock(2) filesafe's lease takes.
const platformRefusal = ""

// geteuid is a seam: an unprivileged test cannot make another user's file.
var geteuid = os.Geteuid

// ownerModeErr refuses a key file whose open descriptor's fstat, fi, shows
// another owner than the effective uid, or a mode bit outside 0600: group
// or other access, owner execute, setuid, setgid or sticky (inode(7)).
func ownerModeErr(path string, fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%w: %s: its owner could not be read", ErrUnsafeKeyFile, path)
	}
	if err := ownerErr(path, st.Uid); err != nil {
		return err
	}
	if perm := st.Mode & 0o7777; perm&^0o600 != 0 {
		return fmt.Errorf("%w: %s: mode %#o, want 0600 or narrower", ErrUnsafeKeyFile, path, perm)
	}
	return nil
}

// ownerErr refuses the key file at path when its owner, uid, is not the
// effective uid.
func ownerErr(path string, uid uint32) error {
	// uid_t is unsigned 32 bits (stat(2)), Stat_t.Uid's type on every system
	// here; os.Geteuid's int holds a uid of 2^31 or more negative on a
	// 32-bit build, which the conversion undoes.
	if euid := uint32(geteuid()); uid != euid { //nolint:gosec // G115: the wrap is the point, as above
		return fmt.Errorf("%w: %s: owned by uid %d, not the effective uid %d", ErrUnsafeKeyFile, path, uid, euid)
	}
	return nil
}

// unreadableErr maps err, a refused open of the key file at path matching
// fs.ErrPermission (open(2): EACCES), with fi its Lstat, or nil. A regular
// file whose owner or mode the checks refuse is refused as a readable one
// is, wrapping err too; the open's error of any other is mapped as any
// other.
func unreadableErr(path string, fi fs.FileInfo, err error) error {
	if fi != nil && fi.Mode().IsRegular() {
		if oerr := ownerModeErr(path, fi); oerr != nil {
			return fmt.Errorf("%w: %w", oerr, err)
		}
	}
	return pathErr(path, err)
}
