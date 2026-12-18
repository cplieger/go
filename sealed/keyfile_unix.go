//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"github.com/cplieger/go/filesafe"
)

// platformRefusal is empty: these systems have file owners, modes and the
// flock(2) filesafe's lease takes.
const platformRefusal = ""

// geteuid is a seam: an unprivileged test cannot make another user's file.
var geteuid = os.Geteuid

// ownerModeErr refuses a key file at p whose fstat, fi, shows another owner
// than the effective uid, or a mode bit outside 0600: group or other
// access, owner execute, setuid, setgid or sticky (inode(7)). The refusal
// wraps cause, where not nil.
func ownerModeErr(p place, fi fs.FileInfo, cause error) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return p.err(ErrUnsafeKeyFile, "its owner could not be read", cause)
	}
	if detail := ownerDetail(st.Uid); detail != "" {
		return p.err(ErrUnsafeKeyFile, detail, cause)
	}
	if perm := st.Mode & 0o7777; perm&^0o600 != 0 {
		return p.err(ErrUnsafeKeyFile, fmt.Sprintf("mode %#o, want 0600 or narrower", perm), cause)
	}
	return nil
}

// ownerDetail says why a key file owned by uid is refused, "" when uid is
// the effective uid.
func ownerDetail(uid uint32) string {
	// uid_t is unsigned 32 bits (stat(2)), Stat_t.Uid's type on every system
	// here; os.Geteuid's int holds a uid of 2^31 or more negative on a
	// 32-bit build, which the conversion undoes.
	if euid := uint32(geteuid()); uid != euid { //nolint:gosec // G115: the wrap is the point, as above
		return fmt.Sprintf("owned by uid %d, not the effective uid %d", uid, euid)
	}
	return ""
}

// unreadableErr maps err, a refused open of the key file at p matching
// fs.ErrPermission (open(2): EACCES), with fi its Lstat, or nil. A regular
// file whose owner or mode the checks refuse is refused as a readable one
// is, wrapping err too; the open's error of any other is mapped as any
// other.
func unreadableErr(p place, fi fs.FileInfo, err error) error {
	if fi != nil && fi.Mode().IsRegular() {
		if oerr := ownerModeErr(p, fi, err); oerr != nil {
			return oerr
		}
	}
	return pathErr(p, err)
}

// lockFileRefusal is filesafe's refusal of the lock file whose Lstat is fi,
// as AcquireLease gives it, nil where it gives none: a symlink, not a
// regular file, or another owner than the effective uid. Like the lease it
// leaves the mode alone: the key directory, checked private first, closes
// the lock file to every other user.
func lockFileRefusal(fi fs.FileInfo) error {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return filesafe.ErrSymlinkTarget
	case !fi.Mode().IsRegular():
		return filesafe.ErrNotRegular
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || ownerDetail(st.Uid) != "" {
		return filesafe.ErrNotOwned
	}
	return nil
}
