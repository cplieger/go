//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// privateDirMode is the mode the private directory forms create with:
// owner-only access.
const privateDirMode os.FileMode = 0o700

// privateDirCreatedHook, when set by a test, runs after ensurePrivateDir
// created the directory and before it opens it, the point where a
// filesystem that ignores the requested mode has already stored its own.
var privateDirCreatedHook func(dir string)

// openSyncParent opens parent read-only for its fsync. It is a package var so
// tests can refuse the open as a parent the effective uid cannot read does.
var openSyncParent = func(parent string) (*os.File, error) {
	return os.OpenFile(parent, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
}

// ensurePrivateDir is EnsurePrivateDir after path validation; the sequence
// is documented there.
func ensurePrivateDir(clean string, c *cfg) (PrivateDirResult, error) {
	created, err := mkdirPrivate(clean)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if created && privateDirCreatedHook != nil {
		privateDirCreatedHook(clean)
	}
	f, err := openDirNoFollow(clean)
	if err != nil {
		return PrivateDirResult{}, racedIfCreated(clean, created, err)
	}
	defer func() { _ = f.Close() }()
	res, err := privateDirVerdict(f, clean, created, c)
	if err != nil {
		if created && !errors.Is(err, ErrRaced) {
			err = removeCreatedAmbient(clean, f, err)
		}
		return PrivateDirResult{}, err
	}
	// The directory stays when its parent sync fails, so its reach is warned
	// on that failing call too.
	warnPrivate(c.logger, "directory", res.Reach)
	if syncErr := syncParent(clean, created); syncErr != nil {
		return PrivateDirResult{}, syncErr
	}
	return res, nil
}

// removeCreatedAmbient is removeCreatedDir for the absolute name clean, open
// as created, its parent opened as a root by name; a parent that no longer
// opens leaves the directory where it is.
func removeCreatedAmbient(clean string, created *os.File, refused error) error {
	want, err := created.Stat()
	if err != nil {
		return refused
	}
	parent, err := os.OpenRoot(dirOpenName(filepath.Dir(clean)))
	if err != nil {
		return refused
	}
	defer parent.Close()
	return removeCreatedDir(parent, filepath.Base(clean), want, refused)
}

// ensurePrivateDirInRoot is EnsurePrivateDirInRoot after argument validation.
func ensurePrivateDirInRoot(root *os.Root, clean string, c *cfg) (PrivateDirResult, error) {
	var (
		res    PrivateDirResult
		judged bool
	)
	err := judgeRootedDir(root, clean, ensureRollback, c.foundOwner(), func(f *os.File, created bool) (err error) {
		res, err = privateDirVerdict(f, clean, created, c)
		judged = err == nil
		return err
	})
	// The directory stays when its parent sync fails, so its reach is warned
	// on that failing call too.
	if err == nil || judged && errors.Is(err, ErrParentNotSynced) {
		warnPrivate(c.logger, "directory", res.Reach)
	}
	if err != nil {
		return PrivateDirResult{}, err
	}
	return res, nil
}

// foundOwner is the uid a directory the private forms find must be owned by:
// WithOwner's, or else the effective uid.
func (c *cfg) foundOwner() int64 {
	if c.owner != nil {
		return int64(c.owner.UID)
	}
	return uidOf(os.Geteuid())
}

// privateDirVerdict judges the directory f is open on, which this call
// created or found. A created one is owned by the effective uid until
// WithOwner's chown (racedIfCreated). A found one must be owned by
// foundOwner. "." is root's own directory, which WithRepairOwnedDir never
// changes. The caller tries to remove a created directory whose verdict
// failed, but for ErrRaced, so a retry need not find it with lists unseen.
func privateDirVerdict(f *os.File, name string, created bool, c *cfg) (PrivateDirResult, error) {
	want := c.foundOwner()
	if created {
		want = uidOf(os.Geteuid())
	}
	fi, err := statOwnedDir(f, name, want)
	if err != nil {
		return PrivateDirResult{}, racedIfCreated(name, created, err)
	}
	if created {
		return createdPrivateDir(f, fi, name, c)
	}
	return foundPrivateDir(f, fi, name, c.repairOwnedDir && name != ".")
}

func createdPrivateDir(f *os.File, fi os.FileInfo, name string, c *cfg) (PrivateDirResult, error) {
	stored, dropped, err := enforcePrivateCreate(f, name, privateDirMode, true)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		if cerr := f.Chown(c.owner.UID, c.owner.GID); cerr != nil {
			return PrivateDirResult{}, cerr
		}
	}
	now, err := f.Stat()
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		if oerr := c.owner.readBackErr(now, name); oerr != nil {
			return PrivateDirResult{}, oerr
		}
	}
	mode := chmodBits(now.Mode())
	return PrivateDirResult{
		Reach:    dataReach(f, now, ReachDir, stored),
		Mode:     mode,
		Created:  true,
		Repaired: dropped || mode != chmodBits(fi.Mode()),
	}, nil
}

// readBackErr refuses fi, read back after WithOwner's chown, unless it is
// owned by o's uid and gid.
func (o *DirOwner) readBackErr(fi os.FileInfo, name string) error {
	if err := ownerErr(fi, name, int64(o.UID)); err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int64(st.Gid) != int64(o.GID) {
		return &NameError{name: new(name), Detail: "the group WithOwner set was not stored"}
	}
	return nil
}

// enforcePrivateCreate makes the object f is open on, which this package just
// created as key material, owner-only where the filesystem allows: the
// inherited access-control entries are dropped, then want is set, which
// recomputes an NFSv4 list (the drop comes first: OpenZFS aclmode=restricted
// refuses a chmod over a list, zfsprops(7)). A list or mode the filesystem
// kept is the reach's to report: stored is false for a mode not stored, and
// dropped reports a changed list.
func enforcePrivateCreate(f *os.File, name string, want os.FileMode, dir bool) (stored, dropped bool, err error) {
	if dropped, err = dropInheritedACL(f, dir); err != nil {
		return false, dropped, &NameError{name: new(name), Detail: "drop the inherited access-control entries", cause: holdCause(err)}
	}
	stored, err = setDataMode(f, want, name)
	return stored, dropped, err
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
	if oerr := ownerErr(fi, dest, uidOf(os.Geteuid())); oerr != nil {
		return nil, oerr
	}
	stored, _, err := enforcePrivateCreate(f, dest, 0o600, false)
	if err != nil {
		return nil, err
	}
	return stagedReach(f, stored)
}

// foundPrivateDir judges an owned directory this call did not create, as
// found, or, when repair is set and it grants group or other access, after a
// chmod to 0700 (which also recomputes an NFSv4 list's mode entries). No
// other entry is touched by this package; what a chmod does to a list is the
// filesystem's (OpenZFS's aclmode decides).
func foundPrivateDir(f *os.File, fi os.FileInfo, name string, repair bool) (PrivateDirResult, error) {
	found := chmodBits(fi.Mode())
	if !repair || found&0o077 == 0 {
		return PrivateDirResult{Reach: dataReach(f, fi, ReachDir, true), Mode: found}, nil
	}
	// statOwnedDir already proved this directory is ours, which is what makes
	// narrowing it our call rather than an intrusion.
	stored, err := setMode(f, privateDirMode, name)
	if err != nil {
		return PrivateDirResult{}, err
	}
	now, err := f.Stat()
	if err != nil {
		return PrivateDirResult{}, err
	}
	mode := chmodBits(now.Mode())
	return PrivateDirResult{Reach: dataReach(f, now, ReachDir, stored), Mode: mode, Repaired: mode != found}, nil
}

// syncParent fsyncs dir's parent. A parent this uid cannot read fails the
// open on every retry, so that refusal is not ErrParentNotSynced; every other
// failure is, the fsync's own whatever its errno. The parent is a name this
// package derived, so every cause is reduced.
func syncParent(dir string, created bool) error {
	parent := filepath.Dir(dir)
	d, err := openSyncParent(parent)
	if err != nil {
		if !errors.Is(err, fs.ErrPermission) {
			return notSyncedErr(parent, created, err)
		}
		return &NameError{
			name:   new(parent),
			Detail: "the parent is not readable by the effective uid, so it cannot be synced (" + foundOrCreated(created) + "; left in place)",
			cause:  holdCause(ReduceOSError(err)),
		}
	}
	defer func() { _ = d.Close() }()
	if err := syncDirFile(d); err != nil {
		return notSyncedErr(parent, created, err)
	}
	return nil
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

// mkdirPrivate creates dir at 0700 and reports whether THIS call created
// it. fs.ErrExist means it did not, not a failure; every other error is the
// filesystem's.
func mkdirPrivate(dir string) (bool, error) {
	err := os.Mkdir(dir, privateDirMode)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return false, err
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
		return foreignDirErr(err, fi, dir, uidOf(os.Geteuid()))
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
// owned by want: that directory's own mode is what refused.
func foreignDirErr(err error, fi os.FileInfo, name string, want int64) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if oerr := ownerErr(fi, name, want); oerr != nil {
		return &NameError{name: new(name), Class: oerr, cause: holdCause(err)}
	}
	return err
}

// statOwnedDir stats the OPEN descriptor and refuses anything that is not
// a directory owned by want: the handle, not the path, so no later check
// depends on the name. The type check is not redundant with O_DIRECTORY: it
// stays true even if the open flags ever change.
func statOwnedDir(f *os.File, dir string, want int64) (os.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsDir() {
		return nil, notDirectory(dir, fi.Mode())
	}
	if err := ownerErr(fi, dir, want); err != nil {
		return nil, err
	}
	return fi, nil
}

// ownerErr is the one producer of *NotOwnedError, returned unless fi is
// owned by want, the effective uid or WithOwner's uid.
func ownerErr(fi os.FileInfo, name string, want int64) error {
	euid := uidOf(os.Geteuid())
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &NotOwnedError{name: new(name), Owner: -1, EUID: euid, ExpectedUID: want}
	}
	if int64(st.Uid) != want {
		return &NotOwnedError{name: new(name), Owner: int64(st.Uid), EUID: euid, ExpectedUID: want}
	}
	return nil
}

// uidOf undoes the wrap os.Geteuid applies where int is 32 bits: uid_t is
// an unsigned 32-bit value, so a uid of 2^31 or more arrives negative.
func uidOf(id int) int64 {
	if id < 0 {
		return int64(id) + 1<<32
	}
	return int64(id)
}
