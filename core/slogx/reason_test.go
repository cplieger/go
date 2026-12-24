package slogx_test

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/slogx"
)

func TestReason(t *testing.T) {
	const secretPath = "/srv/tenant-secret42/config.json"
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"an error without an errno", fmt.Errorf("open %s: denied", secretPath), ""},
		{"a sentinel that wraps no errno", fs.ErrNotExist, ""},
		{"a path error", &fs.PathError{Op: "open", Path: secretPath, Err: syscall.ENOENT}, "no such file or directory"},
		{"a wrapped syscall error", fmt.Errorf("bind %s: %w", secretPath, os.NewSyscallError("bind", syscall.EADDRINUSE)), "address already in use"},
		{"a network error", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "connection refused"},
		{"the first errno of a joined tree", errors.Join(errors.New(secretPath), syscall.EACCES, syscall.ENOENT), "permission denied"},
		{"an errno Go has no name for", fmt.Errorf("ioctl: %w", syscall.Errno(4095)), "errno 4095"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := slogx.Reason(tc.err); got != tc.want {
				t.Errorf("Reason(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}
