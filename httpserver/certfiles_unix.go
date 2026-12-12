//go:build unix

package httpserver

import (
	"os"
	"syscall"
)

// fileOwner is fi's owner UID, or -1 when fi carries no *syscall.Stat_t.
func fileOwner(fi os.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int64(st.Uid)
	}
	return -1
}
