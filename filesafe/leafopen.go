package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// oPath names an entry for fstat(2) and openat(2) alone, granting no access to
// the entry itself, so a parent whose mode permits search but not read still
// yields a usable descriptor. Package syscall does not export O_PATH on
// linux/386, linux/amd64 or linux/arm (syscall/exec_linux_test.go names the
// first two); the value is the same on every Linux architecture.
const (
	oPath          = 0x200000
	oPathDirectory = oPath | syscall.O_DIRECTORY
)

// openatLeaf is the openat(2) every leaf open goes through, a package var so a
// test can drive openLeafAt's EINTR retry.
var openatLeaf = syscall.Openat

// openDirPathInRoot opens dir inside root as a descriptor for openat(2) alone.
// Ancestors, and an in-root symlink at dir itself, resolve through root;
// O_DIRECTORY refuses a FIFO or file there in the same path walk, so no open
// waits on a reader.
func openDirPathInRoot(root *os.Root, dir string) (*os.File, error) {
	f, err := root.OpenFile(dir, oPathDirectory, 0)
	if err != nil {
		return nil, notDirectoryErr(err)
	}
	return f, nil
}

// openLeafAt opens base, one entry inside the already-open directory dir,
// without following a symlink at base: openat(2) on dir's own descriptor, so
// base resolves once, in the kernel. Root.OpenFile cannot refuse a link
// there: it passes O_NOFOLLOW, then reads the link and retries its target
// inside the root (os/root_unix.go), which is resolution, not refusal. flag
// carries the access mode; no-follow, non-blocking and close-on-exec are this
// function's. display becomes the handle's Name, since openat(2) is given
// base alone and a bare base would address the working directory.
func openLeafAt(dir *os.File, base, display string, flag int) (*os.File, error) {
	conn, err := dir.SyscallConn()
	if err != nil {
		return nil, err
	}
	var (
		fd      int
		openErr error
	)
	ctlErr := conn.Control(func(dirfd uintptr) {
		for {
			fd, openErr = openatLeaf(int(dirfd), base,
				flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			// A signal delivered during the open is not a verdict on base.
			if !errors.Is(openErr, syscall.EINTR) {
				return
			}
		}
	})
	if ctlErr != nil {
		return nil, ctlErr
	}
	if openErr != nil {
		return nil, &fs.PathError{Op: "openat", Path: base, Err: openErr}
	}
	return os.NewFile(uintptr(fd), display), nil
}

// leafOpenInRootErr reports whether this platform can open a leaf inside a
// root without following a link at it. Linux can.
func leafOpenInRootErr() error { return nil }

// leafParent is the directory holding a name's final element, opened once for
// openat(2) alone, so a parent whose mode permits search but not read serves:
// the element's lstat and open both run on this one descriptor.
type leafParent struct{ f *os.File }

// openLeafParentInRoot opens the parent of clean inside root, its ancestors
// resolving through root, in-root links included, and returns clean's final
// element. clean must not leave root (validateRootDirName): that element is
// opened with a raw openat(2), which would follow "..".
func openLeafParentInRoot(root *os.Root, clean string) (leafParent, string, error) {
	f, err := openDirPathInRoot(root, filepath.Dir(clean))
	if err != nil {
		return leafParent{}, "", err
	}
	return leafParent{f}, filepath.Base(clean), nil
}

// openLeafParent is openLeafParentInRoot for the absolute clean, whose
// ancestors resolve as any absolute path's do; "/" is "." in itself.
func openLeafParent(clean string) (leafParent, string, error) {
	dir, base := filepath.Dir(clean), filepath.Base(clean)
	if base == string(filepath.Separator) {
		dir, base = clean, "."
	}
	f, err := os.OpenFile(dir, oPathDirectory|syscall.O_CLOEXEC, 0)
	if err != nil {
		return leafParent{}, "", notDirectoryErr(err)
	}
	return leafParent{f}, base, nil
}

func (p leafParent) close() { _ = p.f.Close() }

// lstat reads the entry at base itself, a link included. An O_PATH no-follow
// open names the entry without opening it, so a device or FIFO there sees no
// open.
func (p leafParent) lstat(base string) (os.FileInfo, error) {
	e, err := openLeafAt(p.f, base, base, oPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = e.Close() }()
	return e.Stat()
}

// open opens base with flag on the parent's descriptor, refusing a link at
// base in the kernel; display becomes the handle's Name.
func (p leafParent) open(base, display string, flag int) (*os.File, error) {
	return openLeafAt(p.f, base, display, flag)
}

// openSyncDir opens the directory at base for a flush, refusing a link at base
// in the kernel, so a name renamed aside and replaced by a link back to its
// old place is refused outright, with no identity inference to draw.
func (p leafParent) openSyncDir(base, display string) (*os.File, error) {
	return p.open(base, display, os.O_RDONLY|syscall.O_DIRECTORY)
}

// followsLinks is false here: open refuses a link at the name in the kernel.
func (leafParent) followsLinks() bool { return false }

// openChildDirNoFollow opens name, one directory entry inside parent, without
// following a symlink at it, so pinChildInRoot's refusal of a link planted
// after its Lstat is the kernel's.
func openChildDirNoFollow(parent *os.Root, name string) (*os.File, error) {
	dir, err := openDirPathInRoot(parent, ".")
	if err != nil {
		return nil, ReduceOSError(err)
	}
	defer func() { _ = dir.Close() }()
	f, err := openLeafAt(dir, name, name, os.O_RDONLY|syscall.O_DIRECTORY)
	if err != nil {
		return nil, leafPathErr(err, name)
	}
	return f, nil
}

// lockLeafFollowsLinks is false here: openLockLeaf's kernel refuses a link.
const lockLeafFollowsLinks = false

// openLockLeaf opens the lock file's base name on root's own descriptor, so
// the kernel refuses a symlink at that name rather than resolving it.
func openLockLeaf(root *os.Root, base string, flag int) (*os.File, error) {
	dir, err := openDirPathInRoot(root, ".")
	if err != nil {
		return nil, ReduceOSError(err)
	}
	defer func() { _ = dir.Close() }()
	return openLeafAt(dir, base, base, flag)
}
