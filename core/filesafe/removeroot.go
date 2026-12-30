package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// OpenParentInRoot opens the parent directory of name as its own *os.Root and
// returns it with name's final element. Each component is Lstat-ed, refused as
// a symlink (ErrSymlinkTarget) or another non-directory (ErrNotDirectory),
// opened and confirmed to be the directory inspected (ErrRaced otherwise), so
// two operations on the base through it address one file whatever an ancestor
// does (docs/confinement.md). The root is always a fresh handle the caller
// closes; FailedName gives a refused component. An empty name is ErrEmptyPath;
// an absolute or NUL-holding name, ".", ".." and a nil root ErrUnsafePath.
func OpenParentInRoot(root *os.Root, name string) (*os.Root, string, error) {
	if root == nil {
		return nil, "", fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootEntry(name)
	if err != nil {
		return nil, "", err
	}
	parent, err := pinDirInRoot(root, filepath.Dir(clean))
	if err != nil {
		return nil, "", err
	}
	return parent, filepath.Base(clean), nil
}

// RemoveFileInRoot removes the regular file at name inside root through the
// parent OpenParentInRoot pins, so no ancestor can redirect the removal. A
// directory, symlink, device node, socket or FIFO at the name is refused with
// ErrNotRegular and left as found; the check comes before the unlink, so an
// empty directory a writer of that parent swaps in after it can be removed
// (docs/confinement.md). A missing file matches fs.ErrNotExist. The caller
// owns root; the parent's refusals are OpenParentInRoot's.
func RemoveFileInRoot(root *os.Root, name string) error {
	parent, base, err := OpenParentInRoot(root, name)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()

	// Lstat, not Stat: a symlink must be reported as itself, never resolved.
	// Both name base, the final element of name, so their causes are reduced.
	fi, err := parent.Lstat(base)
	if err != nil {
		return derivedErr(name, "stat the file", err)
	}
	if !fi.Mode().IsRegular() {
		return notRegular(name, fi.Mode())
	}
	return derivedErr(name, "remove the file", parent.Remove(base))
}

// componentChanged is the reason every pin refusal gives for a component that
// is no longer the directory the caller's name reached.
const componentChanged = "a path component of the name changed while it was being opened"

// confirmComponent is the detail of every pin refusal earned while confirming
// a component the Lstat had already proved.
const confirmComponent = "confirm a path component of the name"

// openComponent is the detail of a component that could not be opened.
const openComponent = "open a path component of the name"

// pinOpenHook, when set by a test, runs between an Lstat and the open it
// guards, the window a racing writer swaps the name in.
var pinOpenHook func(name string)

// pinConfirmedHook, when set by a test, runs after a component's no-follow
// confirm and before the OpenRoot that resolves the name a second time, the
// window confirmChildEntry closes.
var pinConfirmedHook func(name string)

// nameChangedUnderOpen reads a failed open of a name an Lstat had just proved,
// for the errnos that say the name itself changed while it was resolving: a
// directory opened through name/. answers ENOTDIR, a directory opened for
// writing EISDIR, a link loop ELOOP, and a device with no listener ENXIO.
// Every classifier of that event reads this one predicate, so none can grow
// or lose a case another keeps.
func nameChangedUnderOpen(err error) bool {
	errno, ok := errors.AsType[syscall.Errno](err)
	return ok && (errno == syscall.ENOTDIR || errno == syscall.EISDIR || errno == syscall.ELOOP || errno == syscall.ENXIO)
}

// nameStoppedResolving reads a failed lstat of a name an earlier stat had
// already proved: only these three say the name itself is gone, where any
// other failure says it cannot be read right now and nothing about what holds
// it. Every re-read of such a name reads this one predicate, the pin's
// confirmChildEntry and the sync target's syncDirRefusal alike, so neither can
// hand a caller retrying on ErrRaced a refusal no retry cures.
func nameStoppedResolving(err error) bool {
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	errno, ok := errors.AsType[syscall.Errno](err)
	return ok && (errno == syscall.ENOTDIR || errno == syscall.ELOOP)
}

// rootOwnRefusal reports a failure that holds no errno and is not a closed
// root: os.Root's own refusal of a name it was resolving.
func rootOwnRefusal(err error) bool {
	_, isErrno := errors.AsType[syscall.Errno](err)
	return !isErrno && !errors.Is(err, os.ErrClosed)
}

// secondLookFailed is the detail of an open that failed and could not be explained,
// because the look at the name after it failed too.
const secondLookFailed = "the open failed, and so did a second look at the name"

func racedOpen(root *os.Root, name string, before os.FileInfo, err error) error {
	return racedLookup(func() (os.FileInfo, error) { return root.Lstat(name) }, name, before, err)
}

// racedLookup classifies an open of name that failed after an Lstat proved a
// directory or a regular file and no symlink, looking name up again by lookup.
// ENOTDIR (a directory is opened through name/.), ELOOP, ENXIO and os.Root's
// own errors mean the name changed. Any other failure is a race when name is
// now gone or not the file the Lstat saw, or is present after an open that found
// nothing: EOPNOTSUPP is a socket's answer off Linux and a FUSE filesystem's
// for an unchanged file. A race is ErrRaced, holding fs.ErrNotExist for a name
// now gone, and a retry gives a clear answer. A second look that fails says
// nothing about the name: its error is named beside the open's. Every other
// failure comes back as it is.
func racedLookup(lookup func() (os.FileInfo, error), name string, before os.FileInfo, err error) error {
	changed := nameChangedUnderOpen(err) || rootOwnRefusal(err)
	if !changed {
		now, lErr := lookup()
		if lErr != nil {
			err = errors.Join(err, ReduceOSError(lErr))
		}
		switch {
		case lErr != nil && !nameStoppedResolving(lErr):
			return &NameError{name: new(name), Detail: secondLookFailed, cause: holdCause(err)}
		case lErr != nil:
			changed = true
		case errors.Is(err, fs.ErrNotExist):
			changed = true // present before and after, absent at the open
		default:
			changed = !os.SameFile(before, now)
		}
	}
	if changed {
		return &NameError{name: new(name), Class: ErrRaced, cause: holdCause(err)}
	}
	return err
}

// pinDirInRoot descends dir component by component from root and returns
// the innermost directory as its own root, each component confirmed to be
// the same directory that was inspected. dir is cleaned and relative, "."
// for root itself.
func pinDirInRoot(root *os.Root, dir string) (*os.Root, error) {
	// A fresh handle even for ".": openat(fd, ".") resolves no name, so it
	// cannot be redirected — the open handle IS the pin.
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, &NameError{name: new("."), Detail: "open the caller's root", cause: holdCause(ReduceOSError(err))}
	}
	if dir == "." {
		return current, nil
	}
	for component := range strings.SplitSeq(dir, string(filepath.Separator)) {
		next, pinErr := pinChildInRoot(current, component)
		// Closed unconditionally: the descent holds one handle at a time.
		_ = current.Close()
		if pinErr != nil {
			return nil, pinErr
		}
		current = next
	}
	return current, nil
}

// pinChildInRoot opens one directory component of parent as its own root,
// refusing anything that is not a real directory, anything whose identity
// changed between the Lstat and the open, and any component that no longer
// denotes that directory itself once the pin is open. name is a component
// this package split from the caller's name, so every cause is reduced.
func pinChildInRoot(parent *os.Root, name string) (*os.Root, error) {
	fi, err := parent.Lstat(name)
	if err != nil {
		return nil, &NameError{name: new(name), Detail: "inspect a path component of the name", cause: holdCause(ReduceOSError(err))}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		// os.Root would otherwise follow it.
		return nil, &NameError{
			name:   new(name),
			Class:  ErrSymlinkTarget,
			Detail: "a path component of the name (mode " + fi.Mode().String() + ")",
		}
	}
	if !fi.IsDir() {
		return nil, &NameError{
			name:   new(name),
			Class:  notDirectory(name, fi.Mode()),
			Detail: "a path component of the name",
		}
	}
	if pinOpenHook != nil {
		pinOpenHook(name)
	}
	if refused := confirmChildNoFollow(parent, name, fi); refused != nil {
		return nil, refused
	}
	if pinConfirmedHook != nil {
		pinConfirmedHook(name)
	}
	next, err := parent.OpenRoot(childDirOpenName(name))
	if err != nil {
		return nil, nameOSErr(name, openComponent, racedOpen(parent, name, fi, ReduceOSError(err)))
	}
	opened, err := next.Stat(".")
	if err != nil {
		_ = next.Close()
		return nil, &NameError{name: new(name), Detail: confirmComponent, cause: holdCause(ReduceOSError(err))}
	}
	if !os.SameFile(fi, opened) {
		_ = next.Close()
		return nil, &NameError{
			name:   new(name),
			Class:  ErrRaced,
			Detail: componentChanged,
		}
	}
	if refused := confirmChildEntry(parent, name, fi); refused != nil {
		_ = next.Close()
		return nil, refused
	}
	return next, nil
}

// confirmChildEntry re-reads the component's own entry once the pin is open.
// OpenRoot resolves name a second time and follows a link planted after
// confirmChildNoFollow; a link to the component's own former place reaches
// the inode that was inspected, so the identity check passes and the pin is
// then held through someone else's entry. A pin is returned only while name
// itself still denotes that directory with no link at it.
func confirmChildEntry(parent *os.Root, name string, fi os.FileInfo) error {
	now, err := parent.Lstat(name)
	switch {
	case err != nil:
		if !nameStoppedResolving(err) {
			return &NameError{name: new(name), Detail: confirmComponent, cause: holdCause(ReduceOSError(err))}
		}
		return &NameError{
			name:   new(name),
			Class:  ErrRaced,
			Detail: componentChanged,
			cause:  holdCause(ReduceOSError(err)),
		}
	case now.Mode()&os.ModeSymlink != 0:
		return &NameError{
			name:   new(name),
			Class:  ErrSymlinkTarget,
			Detail: "a path component of the name became a symlink while it was being opened",
			// ErrRaced too: a planted link is a refusal a retry can cure.
			cause: holdCause(ErrRaced),
		}
	case !os.SameFile(fi, now):
		return &NameError{
			name:   new(name),
			Class:  ErrRaced,
			Detail: componentChanged,
		}
	}
	return nil
}

// confirmChildNoFollow opens name on parent's own descriptor without
// following a link at it, so a link planted after pinChildInRoot's Lstat is
// refused by the kernel instead of resolved by the OpenRoot that follows. A
// link to the component's own former place would otherwise pass the identity
// check, since a renamed directory keeps its inode. Where syscall has no
// openat(2) nothing is opened and confirmChildEntry's re-read of the entry
// stands alone.
func confirmChildNoFollow(parent *os.Root, name string, fi os.FileInfo) error {
	d, err := openChildDirNoFollow(parent, name)
	switch {
	case err == nil && d == nil:
		return nil
	case err != nil:
		return childNoFollowRefusal(parent, name, fi, err)
	}
	defer func() { _ = d.Close() }()
	opened, err := d.Stat()
	if err != nil {
		return &NameError{name: new(name), Detail: confirmComponent, cause: holdCause(ReduceOSError(err))}
	}
	if !os.SameFile(fi, opened) {
		return &NameError{
			name:   new(name),
			Class:  ErrRaced,
			Detail: componentChanged,
		}
	}
	return nil
}

// childNoFollowRefusal names a refused no-follow open of one component by what
// lstat finds there now, because the errno alone cannot tell a link from
// anything else: Linux answers ENOTDIR, not ELOOP, for a symlink refused under
// O_DIRECTORY.
func childNoFollowRefusal(parent *os.Root, name string, fi os.FileInfo, err error) error {
	if now, lerr := parent.Lstat(name); lerr == nil && now.Mode()&os.ModeSymlink != 0 {
		return &NameError{
			name:   new(name),
			Class:  ErrSymlinkTarget,
			Detail: "a path component of the name became a symlink while it was being opened",
			// ErrRaced too: a waiting caller retries a planted link, unlike
			// one the caller's own name points at.
			cause: holdCause(fmt.Errorf("%w: %w", ErrRaced, ReduceOSError(err))),
		}
	}
	return nameOSErr(name, openComponent, racedOpen(parent, name, fi, ReduceOSError(err)))
}
