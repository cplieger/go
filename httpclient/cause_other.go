//go:build !windows

package httpclient

import "syscall"

// A peer RST gives ECONNRESET on the first write and EPIPE on every later one
// (Go ignores SIGPIPE), so which errno surfaces is a timing accident and both
// count as a reset. ETIMEDOUT needs no entry: its Errno.Timeout reports true.
var (
	refusedErrnos = []syscall.Errno{syscall.ECONNREFUSED}
	resetErrnos   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE}
	timeoutErrnos []syscall.Errno
)
