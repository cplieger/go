package osreason_test

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// The table is slogx's TestReason cases at the marker's version, plus the
// shapes filesafe's own errors wrap.
func TestReason(t *testing.T) {
	t.Parallel()
	const secretPath = "/srv/tenant-secret42/config.json"
	type testCase struct {
		err  error
		name string
		want string
	}
	cases := []testCase{
		{name: "nil", err: nil, want: ""},
		{name: "an error without an errno", err: fmt.Errorf("open %s: denied", secretPath), want: ""},
		{name: "a sentinel that wraps no errno", err: fs.ErrNotExist, want: ""},
		{name: "a wrapped syscall error", err: fmt.Errorf("bind %s: %w", secretPath, os.NewSyscallError("bind", syscall.EADDRINUSE)), want: "address already in use"},
		{name: "a network error", err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, want: "connection refused"},
		{name: "the first errno of a joined tree", err: errors.Join(errors.New(secretPath), syscall.EACCES, syscall.ENOENT), want: "permission denied"},
		{name: "a bare errno", err: syscall.ENOSPC, want: syscall.ENOSPC.Error()},
		{name: "a link error", err: &os.LinkError{Op: "rename", Old: secretPath, New: secretPath, Err: syscall.EXDEV}, want: syscall.EXDEV.Error()},
	}
	// On Windows both are system error codes, whose text Go asks FormatMessage for.
	if runtime.GOOS != "windows" {
		cases = append(cases, []testCase{
			{name: "a path error", err: &fs.PathError{Op: "open", Path: secretPath, Err: syscall.ENOENT}, want: "no such file or directory"},
			{name: "an errno Go has no name for", err: fmt.Errorf("ioctl: %w", syscall.Errno(4095)), want: "errno 4095"},
		}...)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := osreason.Reason(tc.err); got != tc.want {
				t.Errorf("Reason(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}
