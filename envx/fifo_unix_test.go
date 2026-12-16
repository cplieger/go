//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package envx

import "syscall"

// mkfifoForTest makes a FIFO at path; made is true, since this platform has
// FIFOs.
func mkfifoForTest(path string) (made bool, err error) {
	return true, syscall.Mkfifo(path, 0o600)
}
