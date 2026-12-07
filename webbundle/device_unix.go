//go:build unix

package webbundle

import (
	"io/fs"
	"syscall"
)

// sameDevice reports whether a and b, as os.Stat or os.Lstat return them,
// lie on one device.
func sameDevice(a, b fs.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return !okA || !okB || sa.Dev == sb.Dev
}
