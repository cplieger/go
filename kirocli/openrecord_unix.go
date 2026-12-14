//go:build unix

package kirocli

import (
	"os"
	"syscall"
)

// openRecord opens with O_NONBLOCK so a FIFO at path cannot block the open; the caller refuses anything not regular.
func openRecord(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- the caller's session directory
}
