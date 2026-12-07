package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// oPathDirectory names a directory for openat(2) alone, granting no access to
// the directory itself, so a parent whose mode permits search but not read
// still yields a usable descriptor. Package syscall does not export O_PATH on
// linux/386, linux/amd64 or linux/arm (syscall/exec_linux_test.go names the
// first two); the value is the same on every Linux architecture.
const oPathDirectory = 0x200000 | syscall.O_DIRECTORY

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

// leafPathErr renames a leaf open's *fs.PathError from the base openat(2) saw
// to the whole name the caller gave.
func leafPathErr(err error, clean string) error {
	if pErr, ok := errors.AsType[*fs.PathError](err); ok {
		return &fs.PathError{Op: pErr.Op, Path: clean, Err: pErr.Err}
	}
	return err
}

// leafOpenInRootErr reports whether this platform can open a leaf inside a
// root without following a link at it. Linux can.
func leafOpenInRootErr() error { return nil }

// openRegularLeafInRoot opens clean's final component read-only through root,
// refusing a symlink at that component in the kernel. The ancestors resolve
// through root, in-root links included, as OpenRegularInRootNoFollow
// documents; only the leaf is opened on the resolved parent's descriptor.
func openRegularLeafInRoot(root *os.Root, clean string) (*os.File, error) {
	parent, err := openDirPathInRoot(root, filepath.Dir(clean))
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	f, err := openLeafAt(parent, filepath.Base(clean), filepath.Join(root.Name(), clean), os.O_RDONLY)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return f, nil
}

// openSyncDirLeafInRoot opens the directory at clean inside root for a flush,
// refusing a symlink at its final component in the kernel. A name renamed
// aside and replaced by a link back to its old place is therefore refused
// outright, with no identity inference to draw.
func openSyncDirLeafInRoot(root *os.Root, clean string) (*os.File, error) {
	parent, err := openDirPathInRoot(root, filepath.Dir(clean))
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	f, err := openLeafAt(parent, filepath.Base(clean), filepath.Join(root.Name(), clean),
		os.O_RDONLY|syscall.O_DIRECTORY)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return f, nil
}

// openChildDirNoFollow opens name, one directory entry inside parent, without
// following a symlink at it, so pinChildInRoot's refusal of a link planted
// after its Lstat is the kernel's.
func openChildDirNoFollow(parent *os.Root, name string) (*os.File, error) {
	dir, err := openDirPathInRoot(parent, ".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	f, err := openLeafAt(dir, name, name, os.O_RDONLY|syscall.O_DIRECTORY)
	if err != nil {
		return nil, leafPathErr(err, name)
	}
	return f, nil
}

// openLockLeafInRoot opens the lock file's base name on root's own
// descriptor, so the kernel refuses a symlink at that name rather than
// resolving it.
func openLockLeafInRoot(root *os.Root, base string, flag int) (*os.File, error) {
	dir, err := openDirPathInRoot(root, ".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return openLeafAt(dir, base, base, flag)
}
