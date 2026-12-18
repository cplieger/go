//go:build !linux

package filesafe

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// openLockLeafInRoot cannot be authoritative here, so it opens nothing:
// leafOpenInRootErr refuses every caller that needs it first.
func openLockLeafInRoot(*os.Root, string, int) (*os.File, error) {
	return nil, leafOpenInRootErr()
}

// leafOpenInRootErr refuses the lease forms that take a name inside an
// *os.Root: package syscall has no Openat on this platform, so no open of the
// lock file's base name can refuse a symlink at it in the kernel, and os.Root
// resolves a final link itself. A lease whose exclusion is weaker than its
// documentation is worse than no lease, so it is refused rather than weakened.
// The absolute-path forms, whose open is os.OpenFile with O_NOFOLLOW, work
// here.
func leafOpenInRootErr() error {
	return fmt.Errorf("%w: a lease on a name inside an *os.Root needs openat(2), which package syscall does not provide on %s: %w",
		ErrModeUnsupported, runtime.GOOS, errors.ErrUnsupported)
}

// openRegularLeafInRoot opens clean read-only through root, which resolves a
// symlink at the final component itself. The refusal is therefore the Lstat
// before this call and the identity check on the descriptor after it: a link
// planted between the two is followed when it resolves to the file that Lstat
// saw, and is ErrRaced for anything else. OpenRegularNoFollow, whose open is
// os.OpenFile with O_NOFOLLOW, refuses a link in the kernel.
func openRegularLeafInRoot(root *os.Root, clean string) (*os.File, error) {
	return root.OpenFile(clean, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// openSyncDirLeafInRoot opens the directory at clean inside root for a flush
// through pinChildInRoot, which refuses a symlink at the final component,
// confirms the opened directory is the one it inspected, and reads the entry
// again afterwards, so a link left in the component's own former place is
// refused rather than followed. Linux refuses that link in the kernel
// instead, on the parent's own descriptor (docs/durability.md).
func openSyncDirLeafInRoot(root *os.Root, clean string) (*os.File, error) {
	parent, base, err := resolveLeafParentInRoot(root, clean)
	if err != nil {
		return nil, ReduceOSError(err) // the parent is a name this package derived
	}
	defer func() { _ = parent.Close() }()
	leaf, err := pinChildInRoot(parent, base)
	if err != nil {
		return nil, err
	}
	defer func() { _ = leaf.Close() }()
	d, err := openDirInRoot(leaf, ".")
	return d, ReduceOSError(err)
}

// resolveLeafParentInRoot opens the parent directory of clean as its own
// root, so a caller can name only clean's final element inside it. Ancestor
// components resolve through root, in-root symlinks included; pinDirInRoot is
// for a caller that must refuse those. The returned root is always a fresh
// handle the caller closes, never root itself.
func resolveLeafParentInRoot(root *os.Root, clean string) (*os.Root, string, error) {
	dir, base := filepath.Dir(clean), filepath.Base(clean)
	open := "."
	if dir != "." {
		// The last component is opened as a directory, so a FIFO swapped in
		// for it answers ENOTDIR instead of blocking the open.
		open = childDirOpenName(dir)
	}
	parent, err := root.OpenRoot(open)
	if err != nil {
		return nil, "", err
	}
	return parent, base, nil
}

// openChildDirNoFollow opens nothing here, so pinChildInRoot keeps its own
// Lstat-and-confirm check: no open of one component's name can refuse a
// symlink at it in the kernel without openat(2).
func openChildDirNoFollow(*os.Root, string) (*os.File, error) { return nil, nil }
