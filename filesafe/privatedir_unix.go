//go:build !windows

package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// privateDirMode is the mode EnsurePrivateDir requests and enforces:
// owner-only access.
const privateDirMode os.FileMode = 0o700

// privateDirCreatedHook, when set by a test, runs after ensurePrivateDir
// created the directory and before it opens it, the point where a
// filesystem that ignores the requested mode has already stored its own.
var privateDirCreatedHook func(dir string)

// fsyncDir opens dir as a directory and fsyncs it. It is a package var so
// tests can record the sync and inject a failure.
var fsyncDir = func(dir string) error {
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// ensurePrivateDir is EnsurePrivateDir after path validation; the sequence
// and every refusal are documented there.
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
		return PrivateDirResult{}, err
	}
	defer func() { _ = f.Close() }()

	fi, err := statOwnedDir(f, clean)
	if err != nil {
		return PrivateDirResult{}, err
	}
	var res PrivateDirResult
	if created {
		res, err = enforceCreatedDir(f, fi, clean, c)
	} else {
		res, err = verifyFoundDir(f, fi, clean, c)
	}
	if err != nil {
		return PrivateDirResult{}, err
	}
	if syncErr := syncParent(clean, created); syncErr != nil {
		return PrivateDirResult{}, syncErr
	}
	return res, nil
}

// enforceCreatedDir sets 0700 on a directory this call created, repairing a
// mode the filesystem widened and dropping the access-control entries it
// inherited, then judges it as CheckPrivateDir would.
func enforceCreatedDir(f *os.File, fi os.FileInfo, clean string, c *cfg) (PrivateDirResult, error) {
	stored, dropped, err := enforcePrivateCreate(f, clean, privateDirMode, true, EnforceMode)
	if err != nil {
		return PrivateDirResult{}, err
	}
	found := chmodBits(fi.Mode())
	widened := found != privateDirMode
	if widened {
		c.logger.Warn("filesafe: created directory did not keep the requested mode; repaired",
			"requested", privateDirMode.String(), "stored", found.String())
	}
	if dropped {
		c.logger.Warn("filesafe: created directory inherited access-control entries; dropped")
	}
	return PrivateDirResult{Mode: stored, Created: true, Repaired: widened || dropped}, nil
}

// enforcePrivateCreate makes the object f is open on, which this package just
// created as key material, owner-only: enforce sets want, the inherited
// access-control entries are dropped, want is set again so an NFSv4 list is
// recomputed from it, and the object is judged. It reports the stored mode
// and whether entries were dropped.
func enforcePrivateCreate(
	f *os.File, name string, want os.FileMode, dir bool, enforce func(*os.File, os.FileMode) (os.FileMode, error),
) (stored os.FileMode, dropped bool, err error) {
	stored, err = enforce(f, want)
	if err != nil {
		return 0, false, err
	}
	dropped, err = dropInheritedACL(f, dir)
	if err != nil {
		return 0, false, aclRefusal(name, "the inherited access-control entries could not be dropped", err)
	}
	if dropped {
		if stored, err = enforce(f, want); err != nil {
			return 0, false, err
		}
	}
	fi, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	if err := privateACLErr(f, fi, name); err != nil {
		return 0, false, err
	}
	return stored, dropped, nil
}

// enforcePrivateTemp makes a new WithMode staging temp owner-only before any
// data goes into it.
func enforcePrivateTemp(f *os.File, dest string) error {
	_, _, err := enforcePrivateCreate(f, dest, 0o600, false, enforceMode)
	return err
}

// verifyFoundDir is the verdict on an owned directory this call did not
// create: private as found, or its mode repaired under WithRepairOwnedDir. An
// access-control grant is never removed, only refused.
func verifyFoundDir(f *os.File, fi os.FileInfo, clean string, c *cfg) (PrivateDirResult, error) {
	found := chmodBits(fi.Mode())
	modeErr := privateModeErr(fi, clean, privateDirTooOpen)
	if modeErr == nil {
		if err := privateACLErr(f, fi, clean); err != nil {
			return PrivateDirResult{}, err
		}
		return PrivateDirResult{Mode: found}, nil
	}
	// statOwnedDir already proved this directory is ours, which is what makes
	// narrowing it our call rather than an intrusion.
	if !c.repairOwnedDir {
		return PrivateDirResult{}, fmt.Errorf(
			"%w; a pre-existing directory is never repaired without WithRepairOwnedDir(true)", modeErr,
		)
	}
	stored, err := EnforceMode(f, privateDirMode)
	if err != nil {
		return PrivateDirResult{}, err
	}
	// Under NFSv4 the chmod recomputed group@ and everyone@, so the list is
	// judged as it stands now.
	now, err := f.Stat()
	if err != nil {
		return PrivateDirResult{}, err
	}
	if err := privateACLErr(f, now, clean); err != nil {
		return PrivateDirResult{}, err
	}
	c.logger.Warn("filesafe: pre-existing directory was not private; repaired",
		"requested", privateDirMode.String(), "found", found.String())
	return PrivateDirResult{Mode: stored, Repaired: true}, nil
}

// checkPrivateDir is CheckPrivateDir after path validation.
func checkPrivateDir(clean string) error {
	f, err := openDirNoFollow(clean)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = checkPrivateDirHandle(f, clean)
	return err
}

// checkPrivateDirInRoot is CheckPrivateDirInRoot after argument validation.
// os.Root follows an in-root symlink at the final component, so the Lstat
// before the open is the refusal, and SameFile proves the open reached the
// directory the Lstat saw.
func checkPrivateDirInRoot(root *os.Root, clean string) error {
	before, err := root.Lstat(clean)
	switch {
	case err != nil:
		return rootDirRefusal(root, clean, err)
	case before.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(clean), Class: ErrSymlinkTarget}
	case !before.IsDir():
		return notDirectory(clean, before.Mode())
	}
	if pinOpenHook != nil {
		pinOpenHook(clean)
	}
	f, err := openDirInRoot(root, clean)
	if err != nil {
		if !errors.Is(err, fs.ErrPermission) {
			return racedOpen(root, clean, before, err)
		}
		// One lookup after the refusal classifies it, so an owner change
		// since the Lstat is seen and a swap is ErrRaced.
		now, lerr := root.Lstat(clean)
		switch {
		case lerr != nil:
			return rootDirRefusal(root, clean, err)
		case !os.SameFile(before, now):
			return &NameError{name: new(clean), Class: ErrRaced, cause: holdCause(err)}
		}
		return foreignDirErr(err, now, clean)
	}
	defer func() { _ = f.Close() }()
	fi, err := checkPrivateDirHandle(f, clean)
	if err != nil {
		return err
	}
	if !os.SameFile(before, fi) {
		return &NameError{name: new(clean), Class: ErrRaced}
	}
	return nil
}

// checkPrivateDirHandle is the private-directory verdict on an open
// directory; ensurePrivateDir reaches the same one through its two halves.
func checkPrivateDirHandle(f *os.File, dir string) (os.FileInfo, error) {
	fi, err := statOwnedDir(f, dir)
	if err != nil {
		return nil, err
	}
	return fi, privateAccessErr(f, fi, dir, privateDirTooOpen)
}

// The mode bits a private directory and a private file refuse: a folder may
// carry setgid or sticky, a key file nothing beyond its owner's read and
// write.
const (
	privateDirTooOpen  os.FileMode = 0o077
	privateFileTooOpen             = ^os.FileMode(0o600)
)

// privateAccessErr refuses fi's object unless neither its mode, by tooOpen,
// nor its access-control list grants another principal access.
func privateAccessErr(f *os.File, fi os.FileInfo, name string, tooOpen os.FileMode) error {
	if err := privateModeErr(fi, name, tooOpen); err != nil {
		return err
	}
	return privateACLErr(f, fi, name)
}

// privateModeErr returns a *ModeTooOpenError when fi's mode carries a bit of
// tooOpen.
func privateModeErr(fi os.FileInfo, name string, tooOpen os.FileMode) error {
	if m := chmodBits(fi.Mode()); m&tooOpen != 0 {
		return &ModeTooOpenError{name: new(name), Mode: m}
	}
	return nil
}

// privateACLErr returns a *ModeTooOpenError when the list on f's object grants
// a principal other than the owner more than the trivial metadata reads, and
// refuses a list it cannot read or decode, since key material must be shown
// owner-only.
func privateACLErr(f *os.File, fi os.FileInfo, name string) error {
	classes, err := fileACLReach(f, fi, os.Geteuid())
	switch {
	case err != nil:
		return aclRefusal(name, "the access-control list could not be evaluated", err)
	case classes != 0:
		return &ModeTooOpenError{name: new(name), Mode: chmodBits(fi.Mode()), Principals: classes}
	}
	return nil
}

// aclRefusal is ErrModeTooOpen for a list that could not be read, decoded or
// rewritten, holding the cause, whose rendering keeps only its errno.
func aclRefusal(name, detail string, err error) error {
	return &NameError{name: new(name), Class: ErrModeTooOpen, Detail: detail, cause: holdCause(err)}
}

// syncParent fsyncs dir's parent. A failure leaves dir in place, created or
// found: another caller may already hold a nil verdict on it, and a retry
// finds it and syncs again. A parent this uid cannot read fails every retry,
// so that one is not ErrParentNotSynced.
func syncParent(dir string, created bool) error {
	parent := filepath.Dir(dir)
	err := fsyncDir(parent)
	if err == nil {
		return nil
	}
	how := "found"
	if created {
		how = "created"
	}
	if errors.Is(err, fs.ErrPermission) {
		return &NameError{
			name:   new(parent),
			Detail: "the parent is not readable by the effective uid, so it cannot be synced (" + how + "; left in place)",
			cause:  holdCause(err),
		}
	}
	return &NameError{
		name:   new(parent),
		Class:  ErrParentNotSynced,
		Detail: how + "; left in place",
		cause:  holdCause(err),
	}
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
		return foreignDirErr(err, fi, dir)
	case fi.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(dir), Class: ErrSymlinkTarget, cause: holdCause(err)}
	default:
		return &NameError{name: new(dir), Class: notDirectory(dir, fi.Mode()), cause: holdCause(err)}
	}
}

// foreignDirErr is ErrNotOwned wrapping err when err is a permission error
// and fi, a directory found by a lookup that passed every parent, has
// another owner: that directory's own mode is what refused.
func foreignDirErr(err error, fi os.FileInfo, name string) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if oerr := ownerErr(fi, name); oerr != nil {
		return &NameError{name: new(name), Class: oerr, cause: holdCause(err)}
	}
	return err
}

// rootDirRefusal names a refusal on root's own directory. os.Root
// exposes no descriptor to fstat, and every lookup through it, "." included,
// needs search permission on that directory, so the owner is that of what
// root.Name() names now, relative to the current directory. A directory moved
// off that name answers err; a name that now names another directory is
// labelled from it. Any other name comes back as err.
func rootDirRefusal(root *os.Root, clean string, err error) error {
	if clean != "." || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	dir := filepath.Clean(root.Name())
	fi, serr := os.Stat(dir)
	if serr != nil || !fi.IsDir() {
		return err
	}
	return foreignDirErr(err, fi, dir)
}

// statOwnedDir stats the OPEN descriptor and refuses anything that is not
// a directory owned by the effective uid — the handle, not the path, so no
// later check depends on the name. The type check is not redundant with
// O_DIRECTORY: it stays true even if the open flags ever change.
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

// ownerErr is the one producer of *NotOwnedError, returned unless fi is
// owned by the effective uid.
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

// uidOf undoes the wrap os.Geteuid applies where int is 32 bits: uid_t is
// an unsigned 32-bit value, so a uid of 2^31 or more arrives negative.
func uidOf(id int) int64 {
	if id < 0 {
		return int64(id) + 1<<32
	}
	return int64(id)
}
