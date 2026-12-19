//go:build darwin || dragonfly || freebsd || illumos || netbsd || openbsd

package filesafe

import (
	"os"
	"path/filepath"
	"syscall"
)

// openLockLeaf opens the lock file of an absolute-path lease by its absolute
// name abs/base with O_NOFOLLOW, so the kernel refuses a symlink at base:
// without openat(2) no open of a name inside root can. The ancestors resolve
// by name here, so the attempt confirms the descriptor against what root's
// lstat read at base, and a redirect is ErrRaced. The InRoot forms never get
// here: leafOpenInRootErr refuses them first.
func openLockLeaf(_ *os.Root, abs, base string, flag int) (*os.File, error) {
	return os.OpenFile(filepath.Join(abs, base), flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
