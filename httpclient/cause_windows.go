package httpclient

import "syscall"

// Winsock reports a socket failure as its WSA code, never as the syscall.E*
// value Go defines on Windows, which only an error built from it carries.
// WSAECONNABORTED counts as a reset, as net's isConnError counts it
// (net/error_windows.go). WSAETIMEDOUT is listed because Errno.Timeout on
// Windows matches only Go's own ETIMEDOUT (syscall/syscall_windows.go).
var (
	refusedErrnos = []syscall.Errno{syscall.ECONNREFUSED, errWSAECONNREFUSED}
	resetErrnos   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, syscall.WSAECONNRESET, syscall.WSAECONNABORTED, errWSAENETRESET}
	timeoutErrnos = []syscall.Errno{errWSAETIMEDOUT}
)

// The Winsock codes (winerror.h) syscall does not name.
const (
	errWSAENETRESET    syscall.Errno = 10052
	errWSAETIMEDOUT    syscall.Errno = 10060
	errWSAECONNREFUSED syscall.Errno = 10061
)
