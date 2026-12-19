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

// leafOpenInRootErr refuses the lease forms that take a name inside an
// *os.Root: package syscall has no Openat on this platform, so no open of the
// lock file's base name can refuse a symlink at it in the kernel, and os.Root
// resolves a final link itself. The absolute-path forms run here on a
// directory they opened themselves: they refuse a link their lstat sees and
// compare what they opened with it (lockLeafFollowsLinks).
func leafOpenInRootErr() error {
	return fmt.Errorf("%w: a lease on a name inside an *os.Root needs openat(2), which package syscall does not provide on %s: %w",
		ErrModeUnsupported, runtime.GOOS, errors.ErrUnsupported)
}

// leafParent is the directory holding a name's final element, opened once as
// a root: the element's lstat and open both run through it. os.Root opens a
// directory for reading, so that parent needs read permission here.
type leafParent struct{ r *os.Root }

// openLeafParentInRoot opens the parent of clean inside root, its ancestors
// resolving through root, in-root links included, and returns clean's final
// element.
func openLeafParentInRoot(root *os.Root, clean string) (leafParent, string, error) {
	dir, base := filepath.Dir(clean), filepath.Base(clean)
	open := "."
	if dir != "." {
		// The last component is opened as a directory, so a FIFO swapped in
		// for it answers ENOTDIR instead of blocking the open.
		open = childDirOpenName(dir)
	}
	r, err := root.OpenRoot(open)
	if err != nil {
		return leafParent{}, "", err
	}
	return leafParent{r}, base, nil
}

// openLeafParent is openLeafParentInRoot for the absolute clean, whose
// ancestors resolve as any absolute path's do; "/" is "." in itself.
func openLeafParent(clean string) (leafParent, string, error) {
	dir, base := filepath.Dir(clean), filepath.Base(clean)
	if base == string(filepath.Separator) {
		dir, base = clean, "."
	}
	r, err := os.OpenRoot(dirOpenName(dir))
	if err != nil {
		return leafParent{}, "", err
	}
	return leafParent{r}, base, nil
}

func (p leafParent) close() { _ = p.r.Close() }

func (p leafParent) lstat(base string) (os.FileInfo, error) { return p.r.Lstat(base) }

// open opens base with flag through the parent, which resolves a link at base
// itself, inside the parent only. The refusal is therefore the lstat before
// this call and the identity check on the descriptor after it: a link planted
// between the two is followed when it resolves to the file the lstat saw, and
// is ErrRaced for anything else.
func (p leafParent) open(base, _ string, flag int) (*os.File, error) {
	return p.r.OpenFile(base, flag|syscall.O_NONBLOCK, 0)
}

// openSyncDir opens the directory at base for a flush through pinChildInRoot,
// which refuses a symlink at base, confirms the opened directory is the one it
// inspected, and reads the entry again afterwards, so a link left in base's
// former place is refused rather than followed (docs/durability.md).
func (p leafParent) openSyncDir(base, _ string) (*os.File, error) {
	if base == "." {
		return openDirInRoot(p.r, ".")
	}
	leaf, err := pinChildInRoot(p.r, base)
	if err != nil {
		return nil, err
	}
	defer func() { _ = leaf.Close() }()
	d, err := openDirInRoot(leaf, ".")
	return d, ReduceOSError(err)
}

// openChildDirNoFollow opens nothing here, so pinChildInRoot keeps its own
// Lstat-and-confirm check: no open of one component's name can refuse a
// symlink at it in the kernel without openat(2).
func openChildDirNoFollow(*os.Root, string) (*os.File, error) { return nil, nil }
