package filesafe

import (
	"os"
	"syscall"
	"unsafe"
)

// atRemoveDir is AT_REMOVEDIR, which package syscall does not export; the
// value is the same on every Linux architecture.
const atRemoveDir = 0x200

// removeHold is what mkdirLevel removes a level it made through: a descriptor
// for the parent itself, taken before the Mkdir, so the removal needs no new
// descriptor and is directory-only (unlinkDirAt).
type removeHold struct{ dir *os.File }

func holdForRemove(parent *os.Root) (removeHold, error) {
	f, err := openDirPathInRoot(parent, ".")
	return removeHold{dir: f}, err
}

func (h removeHold) close() { _ = h.dir.Close() }

func (h removeHold) removeDir(_ *os.Root, base string) error { return unlinkDirAt(h.dir, base) }

// unlinkDirAt removes base inside dir only if it is a directory, with
// unlinkat(2) and AT_REMOVEDIR on dir's own descriptor: os.Root's Remove
// unlinks a file as well.
func unlinkDirAt(dir *os.File, base string) error {
	conn, err := dir.SyscallConn()
	if err != nil {
		return err
	}
	name, err := syscall.BytePtrFromString(base)
	if err != nil {
		return err
	}
	var rmErr error
	if err := conn.Control(func(fd uintptr) {
		_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, fd, uintptr(unsafe.Pointer(name)), atRemoveDir)
		if errno != 0 {
			rmErr = errno
		}
	}); err != nil {
		return err
	}
	return rmErr
}
