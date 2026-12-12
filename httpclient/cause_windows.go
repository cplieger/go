package httpclient

import "syscall"

// Winsock reports a socket failure as its WSA code, never as the syscall.E*
// value Go defines on Windows, which only an error built from it carries.
// WSAECONNABORTED counts as a reset, as net's isConnError counts it
// (net/error_windows.go).
var (
	refusedErrnos = []syscall.Errno{syscall.ECONNREFUSED, errWSAECONNREFUSED}
	resetErrnos   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, syscall.WSAECONNRESET, syscall.WSAECONNABORTED}
)

// errWSAECONNREFUSED is WSAECONNREFUSED (winerror.h), which syscall does not
// name.
const errWSAECONNREFUSED syscall.Errno = 10061
