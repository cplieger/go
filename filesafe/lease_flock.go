//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// lockFileMode is the mode a created lock file gets, so no other user can
// open it and hold the lease against its owner.
const lockFileMode os.FileMode = 0o600

// leaseOpenHook, when set by a test, runs after the lstat that reads what is
// at the lock file and before the open, creation or refusal that follows, and
// again before the reopen after a lost create race: the windows a racing
// writer can swap the name in.
var leaseOpenHook func(base string)

// leaseOpenedHook, when set by a test, runs on the open lock file before the
// flock, the window a racing writer can move the name to another file.
var leaseOpenedHook func(base string)

// leaseLeafOpenHook, when set by a test, runs before each open of the lock
// file's own name, so a test counts attempts rather than the successes
// leaseOpenedHook sees.
var leaseLeafOpenHook func(base string)

// takeLease is one attempt at the lease. It resolves the lock file's directory
// once and works through it, so a swapped ancestor cannot redirect the lock,
// its temp or its cleanup, and the open of the lock file itself refuses a
// symlink at the name in the kernel rather than resolving it. Only then does
// it judge the descriptor's type and owner, flock it, and confirm that
// the file it locked is still the one the caller's name reaches.
func takeLease(t leaseTarget, shared bool) (*Lease, error) {
	a, closeDir, resolveErr := resolveLeaseAttempt(t)
	if resolveErr != nil {
		return nil, resolveErr
	}
	defer closeDir()

	f, before, err := a.open(shared)
	if err != nil {
		return nil, err
	}
	fi, err := a.confirm(f, before)
	if err == nil {
		err = a.lock(f, fi, t, shared)
	}
	if err == nil {
		if leaseLockedHook != nil {
			leaseLockedHook(a.base)
		}
		err = a.coverage(fi, t)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Lease{f: f, target: t}, nil
}

// leaseAttempt is one attempt's working state: the directory the lock file
// lives in, resolved once; the base name every filesystem step uses inside
// that directory; and the name the caller passed, which every refusal reports,
// so a nested name is not reported as its last element.
type leaseAttempt struct {
	dir  lockDir
	base string
	name string
}

// lockDir is the directory one lease attempt works through: the os package for
// an absolute path, or a *os.Root pinned to the lock file's parent for the
// InRoot forms. Every step names the lock file and its temp by base relative
// to this directory, so no component above base resolves a second time after
// the directory was resolved.
type lockDir interface {
	Lstat(name string) (os.FileInfo, error)
	Link(oldname, newname string) error
	Remove(name string) error
	// openLeaf opens base with the given access mode and refuses a symlink at
	// base in the kernel, never resolving it.
	openLeaf(base string, flag int) (*os.File, error)
	// createExcl creates name exclusively at lockFileMode.
	createExcl(name string) (*os.File, error)
}

// osLockDir is lockDir over absolute paths.
type osLockDir struct{}

func (osLockDir) Lstat(name string) (os.FileInfo, error) { return os.Lstat(name) }

func (osLockDir) Link(oldname, newname string) error { return os.Link(oldname, newname) }

func (osLockDir) Remove(name string) error { return os.Remove(name) }

func (osLockDir) openLeaf(base string, flag int) (*os.File, error) {
	return os.OpenFile(base, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func (osLockDir) createExcl(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, lockFileMode)
}

// rootLockDir is lockDir over a *os.Root pinned to the lock file's parent.
type rootLockDir struct{ *os.Root }

func (d rootLockDir) openLeaf(base string, flag int) (*os.File, error) {
	return openLockLeafInRoot(d.Root, base, flag)
}

// createExcl needs no no-follow flag: Go skips its symlink retry for an
// exclusive create, so a link at name is fs.ErrExist rather than a file
// created at the link's target.
func (d rootLockDir) createExcl(name string) (*os.File, error) {
	return d.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NONBLOCK, lockFileMode)
}

var (
	_ lockDir = osLockDir{}
	_ lockDir = rootLockDir{}
)

// resolveLeaseAttempt resolves the directory the lock file lives in, once per
// attempt. The absolute forms work through the os package at the full cleaned
// path. The InRoot forms pin the lock file's parent with pinDirInRoot, which
// refuses a symlink component and confirms each directory it opens, and name
// only base inside it. closeDir closes the pinned parent; the lease keeps no
// handle on it, since Covers reads through the caller's own root.
func resolveLeaseAttempt(t leaseTarget) (leaseAttempt, func(), error) {
	if t.root == nil {
		return leaseAttempt{dir: osLockDir{}, base: t.name, name: t.name}, func() {}, nil
	}
	if unsupported := leafOpenInRootErr(); unsupported != nil {
		return leaseAttempt{}, nil, unsupported
	}
	parent, err := pinDirInRoot(t.root, filepath.Dir(t.name))
	if err != nil {
		return leaseAttempt{}, nil, err
	}
	a := leaseAttempt{dir: rootLockDir{parent}, base: filepath.Base(t.name), name: t.name}
	return a, func() { _ = parent.Close() }, nil
}

// open opens the lock file and returns the descriptor with what the attempt
// read at the name before the open, nil only when this attempt created the
// file. The exclusive form opens for writing, which NFS and SMB need to lock
// (flock(2) "NFS details", "CIFS details"), and creates the file when absent.
// The shared form opens read-only, never creates, and refuses a missing file
// without opening anything, so a link appearing at the name while it decides
// cannot be locked in the lock file's place. A lost create race whose winner
// then vanishes is ErrRaced.
func (a leaseAttempt) open(shared bool) (*os.File, os.FileInfo, error) {
	before, err := a.stat()
	if leaseOpenHook != nil {
		leaseOpenHook(a.base)
	}
	switch {
	case shared:
		if err != nil {
			return nil, nil, err
		}
		f, oerr := a.openExisting(os.O_RDONLY, before)
		return f, before, oerr
	case err == nil:
		f, oerr := a.openExisting(os.O_RDWR, before)
		return f, before, oerr
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, err
	}
	f, lost, err := a.create()
	if !lost {
		return f, nil, err
	}
	// Another creator linked first: reopen the file it made and judge it as a
	// pre-existing lock file. The hook runs again, since this open has its own
	// window.
	if leaseOpenHook != nil {
		leaseOpenHook(a.base)
	}
	before, err = a.statPresent()
	if err != nil {
		return nil, nil, err
	}
	f, err = a.openExisting(os.O_RDWR, before)
	return f, before, err
}

// stat reads what is at base, from the same directory the open uses. An
// ancestor loop is ErrSymlinkTarget; a directory, FIFO, socket or device is
// ErrNotRegular before anything is opened, so a special file stable at the
// name, and the target of a final symlink, are never opened at all; and a
// symlink is left to the open, whose kernel refusal carries the errno this
// platform chose for one. One substituted directly at the name after this
// read is opened, non-blocking, and refused by confirm (docs/leases.md).
func (a leaseAttempt) stat() (os.FileInfo, error) {
	fi, err := a.dir.Lstat(a.base)
	switch {
	case errors.Is(err, syscall.ELOOP):
		return nil, &NameError{name: new(a.name), Class: ErrSymlinkTarget, cause: holdCause(a.cause(err))}
	case err != nil:
		return nil, a.leafErr(err)
	case fi.Mode()&os.ModeSymlink != 0:
		return fi, nil
	case !fi.Mode().IsRegular():
		return nil, notRegular(a.name, fi.Mode())
	}
	return fi, nil
}

// statPresent reads what is at base for an attempt that already found a file
// there: nothing at the name now is ErrRaced, since what it found has gone.
func (a leaseAttempt) statPresent() (os.FileInfo, error) {
	fi, err := a.stat()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, a.raced("the lock file is gone", err)
	}
	return fi, err
}

// openExisting opens the lock file this attempt found. A name whose entry
// disappeared between the read and the open is ErrRaced, with fs.ErrNotExist
// still matching, since the file the attempt found has been removed. Any other
// refusal is named by openRefusal, which needs before to tell a replacement
// from a stable refusal.
func (a leaseAttempt) openExisting(flag int, before os.FileInfo) (*os.File, error) {
	if leaseLeafOpenHook != nil {
		leaseLeafOpenHook(a.base)
	}
	f, err := a.dir.openLeaf(a.base, flag)
	switch {
	case err == nil:
		return f, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, a.raced("the lock file was removed", err)
	}
	return nil, a.openRefusal(err, before)
}

// openRefusal names a refused lock-file open, reading what is at base now
// through the same directory the open used; before is the file the attempt
// read there, which every caller of this path has. A final link is
// ErrSymlinkTarget, whichever errno a kernel picks for one. For any other
// refusal the identity comes first: a name that no longer holds the file the
// attempt read is ErrRaced, because a type or owner verdict about a
// foreign file is not a verdict about the caller's lock file.
func (a leaseAttempt) openRefusal(err error, before os.FileInfo) error {
	fi, lerr := a.dir.Lstat(a.base)
	if errors.Is(err, syscall.ELOOP) || lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return a.symlinkRefusal(err, before)
	}
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return a.raced("the lock file was removed", err)
		}
		return a.leafErr(err)
	}
	if replaced := a.replaced(before, fi); replaced != nil {
		return replaced
	}
	if !fi.Mode().IsRegular() {
		return notRegular(a.name, fi.Mode())
	}
	if oerr := ownerErr(fi, a.name, uidOf(os.Geteuid())); oerr != nil {
		return &NameError{name: new(a.name), Class: oerr, cause: holdCause(a.cause(err))}
	}
	return a.leafErr(err)
}

// symlinkRefusal answers a final-link refusal. A link already at the name is
// terminal: no retry cures a name the caller pointed at a link. A link that
// replaced the regular file the attempt read also matches ErrRaced, so a
// waiting form retries instead of stopping on what is evidence of a race.
func (a leaseAttempt) symlinkRefusal(err error, before os.FileInfo) error {
	if before.Mode()&os.ModeSymlink != 0 {
		return &NameError{name: new(a.name), Class: ErrSymlinkTarget, cause: holdCause(a.cause(err))}
	}
	return &NameError{name: new(a.name), Class: ErrSymlinkTarget, cause: holdCause(fmt.Errorf("%w: %w", ErrRaced, a.cause(err)))}
}

// replaced reports ErrRaced when base no longer holds the file the attempt
// read there.
func (a leaseAttempt) replaced(before, now os.FileInfo) error {
	if os.SameFile(before, now) {
		return nil
	}
	return a.raced("the lock file was replaced", nil)
}

// leafErr wraps a raw failure on base with the name the caller gave, so
// FailedName reports that name. base is that name for the absolute-path
// forms and for a name inside a root with no directory; otherwise it is the
// name's final element, a spelling this package derived, so the cause is
// reduced (cause). nameOSErr decides which errors are already this package's
// own.
func (a leaseAttempt) leafErr(err error) error {
	if a.base == a.name {
		return nameOSErr(a.name, "", err)
	}
	return derivedErr(a.name, "", err)
}

// cause is a raw failure on base as a refusal holds it: whole when base is
// the caller's name, reduced when it is a spelling this package derived.
func (a leaseAttempt) cause(err error) error {
	if a.base == a.name {
		return err
	}
	return ReduceOSError(err)
}

// create makes the lock file at a package temp name in the attempt's own
// directory, sets lockFileMode on it, since the umask may have narrowed it or
// an inherited ACL widened it, and only then links it to base, so nobody opens
// it there at another mode. A mode the filesystem did not store is kept, as
// any lock file's reach is. The bool reports that another creator linked
// first. The later Link and Remove name that temp again, so a cooperating
// writer must leave the staging name alone for the whole attempt
// (docs/leases.md). Every failure names the staging temp, so its cause is
// reduced.
func (a leaseAttempt) create() (*os.File, bool, error) {
	f, tmp, err := a.createTemp()
	if err != nil {
		return nil, false, derivedErr(a.name, "create the lock file", err)
	}
	defer func() { _ = a.dir.Remove(tmp) }()
	if _, err = setDataMode(f, lockFileMode, a.name); err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if err = a.dir.Link(tmp, a.base); err != nil {
		_ = f.Close()
		if errors.Is(err, fs.ErrExist) {
			return nil, true, nil
		}
		return nil, false, derivedErr(a.name, "link the lock file", err)
	}
	return f, false, nil
}

// createTemp creates an exclusive temp beside the lock file, retrying a name
// collision.
func (a leaseAttempt) createTemp() (*os.File, string, error) {
	parent := filepath.Dir(a.base)
	for try := 0; ; try++ {
		tmp := filepath.Join(parent, randomTempName())
		f, err := a.dir.createExcl(tmp)
		if errors.Is(err, fs.ErrExist) && try < 10000 {
			continue
		}
		return f, tmp, err
	}
}

// confirm confirms the descriptor holds the file the attempt read at the name,
// and only then judges it as a data file: a regular file owned by the
// effective uid, whatever its reach. Identity comes first, so a file swapped
// into the name between the read and the open is ErrRaced, which a retry
// cures, rather than a type or owner verdict reported about the caller's lock
// file. before is nil only when this attempt created the file.
func (a leaseAttempt) confirm(f *os.File, before os.FileInfo) (os.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		// A created lock file's descriptor carries its staging name.
		return nil, derivedErr(a.name, "", err)
	}
	if before != nil && !os.SameFile(before, fi) {
		return nil, a.raced("the lock file was replaced", nil)
	}
	if _, err := checkDataFileHandle(f, fi, a.name); err != nil {
		return nil, err
	}
	return fi, nil
}

// lock takes the flock. Contention is reported about the caller's name only
// while the locked file is still the one that name reaches: a nested name
// whose directory moved to another holding a free lock would otherwise
// attribute that file's holder to this lock file, so the busy branch runs the
// same coverage check success does. A second name for the same inode passes,
// since the lock a holder took on that inode is the lock this attempt waits
// for.
func (a leaseAttempt) lock(f *os.File, fi os.FileInfo, t leaseTarget, shared bool) error {
	if leaseOpenedHook != nil {
		leaseOpenedHook(a.base)
	}
	err := flockNonBlocking(f, a.name, shared)
	if !errors.Is(err, errLeaseBusy) {
		return err
	}
	if raced := a.coverage(fi, t); raced != nil {
		return raced
	}
	return err
}

// coverage is the last check before the lease is returned: the locked file is
// the one at base inside the directory this attempt resolved, and, for the
// InRoot forms, the one the caller's own name reaches, which is what Covers
// reads. The second lookup is not the first: a directory swapped above base
// after the pin leaves the lock on a file the caller's name no longer reaches,
// and that is ErrRaced rather than a lease. Both are observations of one
// instant and establish nothing beyond it: a name moved immediately after
// makes Covers false, which is why a holder that must know re-reads it.
func (a leaseAttempt) coverage(fi os.FileInfo, t leaseTarget) error {
	if err := a.sameAtName(fi); err != nil {
		return err
	}
	if t.root == nil {
		return nil // The attempt's own directory is the caller's path.
	}
	at, err := t.lstat()
	switch {
	case errors.Is(err, fs.ErrNotExist),
		errors.Is(err, syscall.ENOTDIR),
		errors.Is(err, syscall.ELOOP):
		// racedOpen's rule: a pinned directory above base replaced by a file
		// (ENOTDIR) or by a symlink loop (ELOOP) leaves the name reaching
		// nothing, which a retry can cure.
		return a.raced("the name no longer reaches the locked lock file", err)
	case err != nil:
		return a.leafErr(err)
	case !os.SameFile(fi, at):
		return a.raced("the name reaches another file", nil)
	}
	return nil
}

// sameAtName reports ErrRaced unless the file the attempt holds is still the
// one at base inside its own directory.
func (a leaseAttempt) sameAtName(fi os.FileInfo) error {
	at, err := a.dir.Lstat(a.base)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return a.raced("the lock file is gone", err)
	case err != nil:
		return a.leafErr(err)
	case !os.SameFile(fi, at):
		return a.raced("the lock file was replaced", nil)
	}
	return nil
}

// raced names a refusal a retry can cure, keeping cause matchable.
func (a leaseAttempt) raced(what string, cause error) error {
	return &NameError{name: new(a.name), Class: ErrRaced, Detail: what, cause: holdCause(a.cause(cause))}
}

// flockNonBlocking takes flock(2) with LOCK_NB, retrying EINTR. A lock held
// elsewhere is errLeaseBusy.
func flockNonBlocking(f *os.File, name string, shared bool) error {
	how := syscall.LOCK_EX
	if shared {
		how = syscall.LOCK_SH
	}
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			return errLeaseBusy
		default:
			return &NameError{
				name:   new(name),
				Detail: "flock the lock file",
				cause:  holdCause(&fs.PathError{Op: "flock", Path: name, Err: err}),
			}
		}
	}
}
