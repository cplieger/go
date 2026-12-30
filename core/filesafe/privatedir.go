package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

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

// privateDirMode is the mode the open forms create with: owner-only access.
const privateDirMode os.FileMode = 0o700

// privateDirCreatedHook, when set by a test, runs after an open form created
// the leaf and before it reads what it made, the point where a filesystem that
// ignores the requested mode has already stored its own.
var privateDirCreatedHook func(dir string)

// openParentOf opens clean's parent once as a root for an absolute open form,
// so the create, the verdict, a rollback and the sync go through that one
// handle while errors name clean, and returns the leaf's name inside it: "."
// for "/", which is judged as that root's own directory.
func openParentOf(clean string) (*os.Root, string, error) {
	parent, rel := filepath.Dir(clean), filepath.Base(clean)
	if parent == clean {
		rel = "."
	}
	root, err := os.OpenRoot(dirOpenName(parent))
	if err != nil {
		return nil, "", derivedErr(clean, "open the parent", err)
	}
	return root, rel, nil
}

// privateDirVerdict is dataDirReach for a directory that holds keys: one this
// call created loses its inherited access-control entries too. The caller tries
// to remove a created directory whose verdict failed, but for ErrRaced, so a
// retry need not find it with lists unseen.
func privateDirVerdict(f *os.File, name string, created bool) (*Reach, error) {
	fi, err := statOwnedDir(f, name)
	if err != nil {
		return nil, racedIfCreated(name, created, err)
	}
	stored := true
	if created {
		if stored, err = enforcePrivateCreate(f, name, privateDirMode, true); err != nil {
			return nil, err
		}
		if fi, err = f.Stat(); err != nil {
			return nil, err
		}
	}
	return dataReach(f, fi, ReachDir, stored), nil
}

// enforcePrivateCreate makes the object f is open on, which this package just
// created as key material, owner-only where the filesystem allows: the
// inherited access-control entries are dropped, then want is set, which
// recomputes an NFSv4 list (the drop comes first: OpenZFS aclmode=restricted
// refuses a chmod over a list, zfsprops(7)). A list or mode the filesystem
// kept is the reach's to report: stored is false for a mode not stored.
func enforcePrivateCreate(f *os.File, name string, want os.FileMode, dir bool) (stored bool, err error) {
	if err = dropInheritedACL(f, dir); err != nil {
		return false, &NameError{name: new(name), Detail: "drop the inherited access-control entries", cause: holdCause(err)}
	}
	return setDataMode(f, want, name)
}

// enforcePrivateTemp refuses a new WithMode staging temp owned by another
// uid, as a mount that maps its creator to a shared uid leaves it, then makes
// it owner-only where the filesystem allows before any data goes into it, and
// reports its reach then.
func enforcePrivateTemp(f *os.File, dest string) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if oerr := ownerErr(fi, dest); oerr != nil {
		return nil, oerr
	}
	stored, err := enforcePrivateCreate(f, dest, 0o600, false)
	if err != nil {
		return nil, err
	}
	return stagedReach(f, stored)
}

// notSyncedErr is ErrParentNotSynced for parent, a name this package derived,
// so its cause is reduced. The directory stays in place, created or found:
// another caller may already hold a nil verdict on it, and a retry finds it
// and syncs again.
func notSyncedErr(parent string, created bool, err error) error {
	return &NameError{
		name:   new(parent),
		Class:  ErrParentNotSynced,
		Detail: foundOrCreated(created) + "; left in place",
		cause:  holdCause(ReduceOSError(err)),
	}
}

func foundOrCreated(created bool) string {
	if created {
		return "created"
	}
	return "found"
}

// openDirNoFollow opens dir with O_DIRECTORY|O_NOFOLLOW, so the kernel
// refuses a non-directory or a final-component link before this process holds
// a descriptor, and O_NONBLOCK, so a planted FIFO cannot stall the open. Which
// errno names that refusal differs by kernel, hence occupantRefusal.
func openDirNoFollow(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, occupantRefusal(err, dir, func() (os.FileInfo, error) { return os.Lstat(dir) })
	}
	return f, nil
}

// occupantRefusal names a refused open by what lstat finds at dir, since
// each kernel picks its own errno (a link is ENOTDIR on Linux, EMLINK on
// FreeBSD; a socket is EOPNOTSUPP on OpenBSD): ErrSymlinkTarget for a link,
// ErrNotDirectory for another non-directory, foreignDirErr's answer for a
// directory, the open's error for a failed lstat. A name swapped in after
// the failed open can only mislabel the error, never admit a descriptor.
func occupantRefusal(err error, dir string, lstat func() (os.FileInfo, error)) error {
	fi, lerr := lstat()
	switch {
	case lerr != nil:
		return err
	case fi.IsDir():
		return foreignDirErr(err, fi, dir)
	case fi.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(dir), Class: ErrSymlinkTarget, cause: holdCause(err)}
	default:
		return &NameError{name: new(dir), Class: notDirectory(dir, fi.Mode()), cause: holdCause(err)}
	}
}

// racedIfCreated is ErrRaced holding err when err is ErrNotOwned about a
// directory this call created, which mkdir gave the effective uid: another
// owner there means the name, or the object behind it, changed since. Any
// other err comes back as it is.
func racedIfCreated(name string, created bool, err error) error {
	if !created || !errors.Is(err, ErrNotOwned) {
		return err
	}
	return &NameError{name: new(name), Class: ErrRaced, Detail: "the created directory has another owner", cause: holdCause(err)}
}

// foreignDirErr is ErrNotOwned wrapping err when err is a permission error
// and fi, a directory found by a lookup that passed every parent, is not
// owned by the effective uid: that directory's own mode is what refused.
func foreignDirErr(err error, fi os.FileInfo, name string) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if oerr := ownerErr(fi, name); oerr != nil {
		return &NameError{name: new(name), Class: oerr, cause: holdCause(err)}
	}
	return err
}

// statOwnedDir stats the OPEN descriptor and refuses anything that is not
// a directory the effective uid owns: the handle, not the path, so no later
// check depends on the name. The type check is not redundant with O_DIRECTORY:
// it stays true even if the open flags ever change.
func statOwnedDir(f *os.File, dir string) (os.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsDir() {
		return nil, notDirectory(dir, fi.Mode())
	}
	if err := ownerErr(fi, dir); err != nil {
		return nil, err
	}
	return fi, nil
}

// ownerErr is the one producer of *NotOwnedError, returned unless the
// effective uid owns fi.
func ownerErr(fi os.FileInfo, name string) error {
	euid := uidOf(os.Geteuid())
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &NotOwnedError{name: new(name), Owner: -1, EUID: euid}
	}
	if int64(st.Uid) != euid {
		return &NotOwnedError{name: new(name), Owner: int64(st.Uid), EUID: euid}
	}
	return nil
}

// uidOf undoes the wrap os.Geteuid and a conversion to int apply where int is 32
// bits: uid_t and gid_t are unsigned 32-bit values, so an id of 2^31 or more arrives
// negative.
func uidOf(id int) int64 {
	if id < 0 {
		return int64(id) + 1<<32
	}
	return int64(id)
}
