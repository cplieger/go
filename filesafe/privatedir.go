package filesafe

import (
	"fmt"
	"os"
	"path/filepath"
)

// PrivateDirResult reports the outcome of one EnsurePrivateDir call, and only
// beside a nil error: a non-nil error means no verdict, not "nothing
// happened", since the mkdir may have succeeded before a later step refused
// the result. Treat a failure as fatal, except ErrParentNotSynced: the
// directory was left in place, and a retry finds it and syncs again.
type PrivateDirResult struct {
	// Mode is the mode the filesystem actually stored, read back from the
	// open handle (permission bits plus setuid/setgid/sticky). Always 0700
	// when the error is nil, except on the pre-existing-and-already-private
	// path, where it is what was found.
	Mode os.FileMode
	// Created reports whether THIS call created the directory, one no other
	// writer has ever held a name to, so a widened mode is always repaired.
	Created bool
	// Repaired reports whether this call made the directory private: a
	// Created directory whose stored mode was not what was asked or that
	// inherited access-control entries (both always repaired, the entries
	// dropped), or, under WithRepairOwnedDir, a pre-existing owned directory
	// whose mode granted group or other access.
	Repaired bool
}

// EnforceMode sets want on the open file or directory f (fchmod), reads the
// mode back from the handle (fstat) and returns what the filesystem stored,
// since the umask narrows a requested mode and an inherited ACL can widen it
// (docs/file-modes.md). A mismatch in the permission, setuid, setgid or sticky
// bits returns ErrModeNotStored with the stored mode. A nil f returns
// ErrUnsafePath; Windows returns ErrModeUnsupported and leaves f unchanged.
func EnforceMode(f *os.File, want os.FileMode) (os.FileMode, error) {
	if f == nil {
		return 0, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	if err := modesSupported(); err != nil {
		return 0, fmt.Errorf("%w: EnforceMode", err)
	}
	// (*os.File).Chmod is fchmod(2) on the descriptor, not chmod(2) on the name.
	if err := f.Chmod(want); err != nil {
		return 0, nameOSErr(filepath.Clean(f.Name()), "chmod the open file", err)
	}
	fi, err := f.Stat()
	if err != nil {
		return 0, nameOSErr(filepath.Clean(f.Name()), "stat the open file", err)
	}
	stored, asked := chmodBits(fi.Mode()), chmodBits(want)
	if stored != asked {
		return stored, &ModeNotStoredError{name: new(filepath.Clean(f.Name())), Requested: asked, Stored: stored}
	}
	return stored, nil
}

// enforceMode is EnforceMode for the write path, EnsureDataDir and
// EnsurePrivateDir's create. It is a package var so tests can stand in for a
// filesystem that refuses a mode.
var enforceMode = EnforceMode

// chmodBits reduces a mode to the bits chmod(2) can set, dropping the type
// bits so a file and a directory compare.
func chmodBits(m os.FileMode) os.FileMode {
	return m.Perm() | m&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)
}

// octalMode renders chmodBits(m) in chmod(1) octal. os.FileMode keeps setuid,
// setgid and sticky above the low 12 bits, so %o alone would print a sticky
// 0770 as 04000770.
func octalMode(m os.FileMode) string {
	o := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		o |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		o |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		o |= 0o1000
	}
	return fmt.Sprintf("%#o", o)
}

// EnsurePrivateDir creates the one absolute directory level dir at 0700 if
// absent, proves it private from an open handle as CheckPrivateDir does, then
// fsyncs dir's parent (docs/file-modes.md). A directory it created has its
// inherited access-control entries dropped; a grant on one it found is
// refused, never removed. Refusals are CheckPrivateDir's, ErrModeTooOpen
// unless WithRepairOwnedDir repairs the mode, ErrModeNotStored,
// fs.ErrPermission for an unreadable parent, and ErrParentNotSynced, the one
// worth a retry. On Windows a valid dir returns ErrModeUnsupported.
func EnsurePrivateDir(dir string, opts ...PrivateDirOption) (PrivateDirResult, error) {
	c := buildPrivateDirCfg(opts)
	clean, err := validateAbsClean(dir)
	if err != nil {
		return PrivateDirResult{}, err
	}
	res, err := ensurePrivateDir(clean, c)
	return res, nameOSErr(clean, "ensure the private directory", err)
}

// CheckPrivateDir proves from an open handle that the absolute dir is a
// directory, not a symlink, owned by the effective uid, with no group or other
// mode bit and no access-control entry granting another principal more than
// the metadata reads, creating, changing and syncing nothing. A missing dir
// matches fs.ErrNotExist, an unsearchable parent fs.ErrPermission. Refusals
// (errors.Is): ErrEmptyPath, ErrUnsafePath, ErrSymlinkTarget,
// ErrNotDirectory, ErrNotOwned and ErrModeTooOpen, an unreadable list
// included. On Windows a valid dir returns ErrModeUnsupported.
func CheckPrivateDir(dir string) error {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return err
	}
	return nameOSErr(clean, "check the private directory", checkPrivateDir(clean))
}

// CheckPrivateDirInRoot is CheckPrivateDir for name inside root, where "."
// checks root's own directory as it is now. A symlink at name is refused, an
// in-root symlinked ancestor resolves, and a name whose identity changes
// during the check is ErrRaced. A relative, NUL-free name that stays inside
// root is required (ErrEmptyPath, ErrUnsafePath) and a nil root returns
// ErrUnsafePath.
func CheckPrivateDirInRoot(root *os.Root, name string) error {
	if root == nil {
		return fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return err
	}
	return nameOSErr(clean, "check the private directory", checkPrivateDirInRoot(root, clean))
}

// CheckDataDir proves from an open handle that the absolute dir is a
// directory, not a symlink, owned by the effective uid, and reports who else
// can reach it by mode or access-control list: nil for the owner alone, a
// *Reach of Kind ReachDir naming the classes, or Kind ReachUnproven when that
// could not be shown. Reach is the operator's call and never refuses.
// Refusals (errors.Is): ErrEmptyPath, ErrUnsafePath, ErrSymlinkTarget,
// ErrNotDirectory and ErrNotOwned; a missing dir matches fs.ErrNotExist. On
// Windows a valid dir returns ErrModeUnsupported.
func CheckDataDir(dir string) (*Reach, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, err
	}
	reach, err := checkDataDir(clean)
	return reach, nameOSErr(clean, "check the data directory", err)
}

// EnsureDataDir creates the one absolute directory level dir at 0700 if
// absent, proves it is a directory the effective uid owns, fsyncs its parent
// and reports its reach as CheckDataDir does. It keeps the access-control
// entries a created directory inherits and never changes one it found; a
// created directory whose 0700 was not stored reports ReachUnproven.
// Refusals are CheckDataDir's, fs.ErrPermission for an unreadable parent, and
// ErrParentNotSynced, the one worth a retry. On Windows a valid dir returns
// ErrModeUnsupported.
func EnsureDataDir(dir string) (*Reach, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, err
	}
	reach, err := ensureDataDir(clean)
	return reach, nameOSErr(clean, "ensure the data directory", err)
}

// CheckDataDirInRoot is CheckDataDir for name inside root, where "." judges
// root's own directory as it is now. Names resolve as in
// CheckPrivateDirInRoot, its arguments are refused as there, and errors name
// name, relative to root.
func CheckDataDirInRoot(root *os.Root, name string) (*Reach, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, err
	}
	reach, err := checkDataDirInRoot(root, clean)
	return reach, nameOSErr(clean, "check the data directory", err)
}

// EnsureDataDirInRoot is EnsureDataDir for name inside root: it creates the
// leaf, opens it and fsyncs the parent, found or created, through one handle
// on name's resolved parent, so an unreadable parent is fs.ErrPermission
// before any create, and ErrParentNotSynced names that parent, relative to
// root. "." judges root's own directory with no create, chmod or sync. Names
// and arguments are CheckDataDirInRoot's.
func EnsureDataDirInRoot(root *os.Root, name string) (*Reach, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, err
	}
	reach, err := ensureDataDirInRoot(root, clean)
	return reach, nameOSErr(clean, "ensure the data directory", err)
}
