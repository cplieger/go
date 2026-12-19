//go:build darwin || dragonfly || freebsd || illumos || netbsd || openbsd

package filesafe

import (
	"os"
	"syscall"
)

// lockLeafFollowsLinks is true here: package syscall has no openat(2), so
// openLockLeaf goes through os.Root, which follows a link at the name inside
// the root, and the attempt refuses a link its lstat sees before any open.
const lockLeafFollowsLinks = true

// openLockLeaf opens the lock file's base name through root, the directory the
// attempt opened, non-blocking. A link planted at the name after the
// attempt's lstat is followed inside root only: the compare with that lstat
// refuses another file, and the coverage look refuses a link left at the
// name (ErrRaced). The InRoot forms never get here: leafOpenInRootErr
// refuses them first.
func openLockLeaf(root *os.Root, base string, flag int) (*os.File, error) {
	return root.OpenFile(base, flag|syscall.O_NONBLOCK, 0)
}
