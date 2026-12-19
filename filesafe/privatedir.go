package filesafe

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// PrivateDirResult reports the outcome of one EnsurePrivateDir or
// EnsurePrivateDirInRoot call, and only beside a nil error: a non-nil error
// means no verdict, not "nothing happened", since the mkdir may have succeeded
// before a later step failed. Treat a failure as fatal, except
// ErrParentNotSynced: the directory was left in place, and a retry finds it
// and syncs again.
type PrivateDirResult struct {
	// Reach reports who besides the directory's owner can reach it, as
	// CheckDataDir does: nil for the owner alone. The call also logs it as a
	// warning (WithLogger).
	Reach *Reach
	// Mode is the mode read back from the open handle (permission bits plus
	// setuid, setgid and sticky): 0700 for a directory this call created
	// unless the filesystem did not store it, which Reach then reports.
	Mode os.FileMode
	// Created reports whether THIS call created the directory.
	Created bool
	// Repaired reports whether this call changed the directory: the mode of
	// one it created that the filesystem had widened, the access-control
	// entries one it created inherited, or, under WithRepairOwnedDir, the mode
	// of a pre-existing directory that granted group or other access.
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
	return setAndReadMode(f, want, filepath.Clean(f.Name()), nameOSErr)
}

// setAndReadMode is EnforceMode's steps on f, whose refusals name name: wrap
// gives an operating-system failure that name, nameOSErr for the caller's own
// file and derivedErr for a descriptor this package opened.
func setAndReadMode(f *os.File, want os.FileMode, name string, wrap func(name, detail string, err error) error) (os.FileMode, error) {
	// (*os.File).Chmod is fchmod(2) on the descriptor, not chmod(2) on the name.
	if err := f.Chmod(want); err != nil {
		return 0, wrap(name, "chmod the open file", err)
	}
	fi, err := f.Stat()
	if err != nil {
		return 0, wrap(name, "stat the open file", err)
	}
	stored, asked := chmodBits(fi.Mode()), chmodBits(want)
	if stored != asked {
		return stored, &ModeNotStoredError{name: new(name), Requested: asked, Stored: stored}
	}
	return stored, nil
}

// enforceMode is EnforceMode for the write path, the probes, the lease and
// the directory forms, on a descriptor this package opened: its refusals name
// name, the destination or name the caller gave, never the descriptor's own
// name, and its causes are reduced (derivedErr). It is a package var so tests
// can stand in for a filesystem that refuses a mode.
var enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
	return setAndReadMode(f, want, name, derivedErr)
}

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

// EnsurePrivateDir creates the one absolute directory level dir if absent,
// owner-only (0700, inherited access-control entries dropped where the
// filesystem allows), proves it is a directory, not a symlink, owned by the
// effective uid, fsyncs its parent, and reports its reach as CheckDataDir
// does, logging one path-free warning when it is not nil. The parent is
// opened once and every step, a refused create's removal included, goes
// through it, as in EnsurePrivateDirInRoot. A found directory is judged, not
// changed, unless WithRepairOwnedDir narrows its mode. Refusals are
// CheckDataDir's, ErrInvalidArgument for WithOwner, fs.ErrPermission for an
// unreadable parent, before anything is created, and ErrParentNotSynced, the
// one worth a retry.
func EnsurePrivateDir(dir string, opts ...PrivateDirOption) (PrivateDirResult, error) {
	c := buildPrivateDirCfg(opts)
	clean, err := validateAbsClean(dir)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		return PrivateDirResult{}, fmt.Errorf("%w: WithOwner applies to EnsurePrivateDirInRoot only", ErrInvalidArgument)
	}
	res, err := ensurePrivateDir(clean, c)
	return res, nameOSErr(clean, "ensure the private directory", err)
}

// EnsurePrivateDirInRoot is EnsurePrivateDir for name inside root: it creates
// the leaf, opens it and fsyncs the parent, found or created, through one
// handle on name's resolved parent, as EnsureDataDirInRoot does. "." judges
// root's own directory with no create, chmod or sync. Under WithOwner the
// directory it creates is given that owner, and one it finds must already
// have it. Names and arguments are CheckDataDirInRoot's.
func EnsurePrivateDirInRoot(root *os.Root, name string, opts ...PrivateDirOption) (PrivateDirResult, error) {
	if root == nil {
		return PrivateDirResult{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	c := buildPrivateDirCfg(opts)
	clean, err := validateRootDirName(name)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if oerr := c.withOwnerErr(clean); oerr != nil {
		return PrivateDirResult{}, oerr
	}
	res, err := ensurePrivateDirInRoot(root, clean, clean, c)
	return res, nameOSErr(clean, "ensure the private directory", err)
}

// CheckPrivateDir judges dir as CheckDataDir does, refusing what it refuses.
// When dir is reachable by others it logs one path-free warning through
// slog.Default() and returns nil.
//
// Deprecated: use CheckDataDir, which returns the reach. CheckPrivateDir no
// longer refuses a directory for its reach and goes at the next major version.
func CheckPrivateDir(dir string) error {
	reach, err := CheckDataDir(dir)
	if err != nil {
		return err
	}
	warnPrivate(slog.Default(), "directory", reach)
	return nil
}

// CheckPrivateDirInRoot is CheckPrivateDir for name inside root, judged as
// CheckDataDirInRoot does.
//
// Deprecated: use CheckDataDirInRoot, which returns the reach.
// CheckPrivateDirInRoot no longer refuses a directory for its reach and goes
// at the next major version.
func CheckPrivateDirInRoot(root *os.Root, name string) error {
	reach, err := CheckDataDirInRoot(root, name)
	if err != nil {
		return err
	}
	warnPrivate(slog.Default(), "directory", reach)
	return nil
}

// warnPrivate's warning names no path: reach, rendered, is its one attribute.
func warnPrivate(l *slog.Logger, what string, reach *Reach) {
	if reach != nil {
		l.Warn("filesafe: private "+what+" is not shown owner-only", "reach", reach.String())
	}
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
// root's own directory as it is now. A symlink at name is refused, an in-root
// symlinked ancestor resolves, and a name whose identity changes during the
// check is ErrRaced. A relative, NUL-free name that stays inside root is
// required (ErrEmptyPath, ErrUnsafePath), a nil root returns ErrUnsafePath,
// and errors name name, relative to root.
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
