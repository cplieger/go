package filesafe

import (
	"os"
	"syscall"
	"unsafe"
)

// atRemoveDir is AT_REMOVEDIR, which package syscall does not export; the
// value is the same on every Linux architecture.
const atRemoveDir = 0x200

// removeDirAt removes base inside parent only if it is a directory, with
// unlinkat(2) and AT_REMOVEDIR on a descriptor for parent itself: os.Root's
// Remove unlinks a file as well.
func removeDirAt(parent *os.Root, base string) error {
	d, err := openDirPathInRoot(parent, ".")
	if err != nil {
		return err
	}
	defer d.Close()
	conn, err := d.SyscallConn()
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
