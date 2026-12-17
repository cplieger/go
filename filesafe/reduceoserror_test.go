package filesafe_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// pathAs is an error whose As method hands errors.As a *fs.PathError that is
// not in its Unwrap tree.
type pathAs struct{ pe *fs.PathError }

func (e pathAs) Error() string { return "as: " + e.pe.Error() }

func (e pathAs) As(target any) bool {
	p, ok := target.(**fs.PathError)
	if ok {
		*p = e.pe
	}
	return ok
}

func TestReduceOSError(t *testing.T) {
	t.Parallel()
	const secret = "/run/secrets/tenant-42/lock"
	dir := t.TempDir()
	missing := filepath.Join(dir, "tenant-42")
	_, openErr := os.Open(missing)
	renameErr := os.Rename(missing, filepath.Join(dir, "other"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	_, escapeErr := root.Open("../tenant-42")
	if escapeErr == nil || errors.Is(escapeErr, fs.ErrNotExist) {
		t.Fatalf("os.Root.Open(..) = %v, want an escape refusal", escapeErr)
	}
	escapeCause := errors.Unwrap(escapeErr)
	pathErr := func(cause error) error { return &fs.PathError{Op: "open", Path: secret, Err: cause} }
	cases := []struct {
		err, want error
		name      string
	}{
		{name: "a path error", err: pathErr(syscall.ENOENT), want: syscall.ENOENT},
		{name: "a syscall error", err: os.NewSyscallError("getwd", syscall.EACCES), want: syscall.EACCES},
		{name: "a cause that is not an errno", err: pathErr(fs.ErrInvalid), want: fs.ErrInvalid},
		{name: "an os.Root refusal", err: escapeErr, want: escapeCause},
		{name: "a wrapped path error", err: fmt.Errorf("load %s: %w", "lock", pathErr(syscall.EACCES)), want: syscall.EACCES},
		{name: "the first of a join", err: errors.Join(&os.LinkError{Op: "rename", Old: secret, New: secret + ".new", Err: syscall.EXDEV}, pathErr(syscall.ENOENT)), want: syscall.EXDEV},
		{name: "a path error inside a cause", err: pathErr(fmt.Errorf("x: %w", &os.LinkError{Op: "link", Old: secret, New: secret, Err: fs.ErrInvalid})), want: fs.ErrInvalid},
		{name: "a path error behind an As method", err: pathAs{pe: &fs.PathError{Op: "stat", Path: secret, Err: syscall.ENOTDIR}}, want: syscall.ENOTDIR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(tc.err)
			if got != tc.want {
				t.Errorf("ReduceOSError(%q) = %#v, want %#v", tc.err, got, tc.want)
			}
			noPath(t, got, secret, missing)
		})
	}
	// A real failure carries the platform's own errno, which on Windows is
	// not syscall.ENOENT.
	for name, err := range map[string]error{"a failed open": openErr, "a failed rename": renameErr} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(err)
			if _, ok := got.(syscall.Errno); !ok || !errors.Is(got, fs.ErrNotExist) {
				t.Errorf("ReduceOSError(%q) = %#v, want an errno matching fs.ErrNotExist", err, got)
			}
			noPath(t, got, secret, missing)
		})
	}
	t.Run("a path error with no cause", func(t *testing.T) {
		t.Parallel()
		got := filesafe.ReduceOSError(&fs.PathError{Op: "open", Path: secret})
		if got == nil {
			t.Fatal("ReduceOSError of a path error with no cause = nil, want an error")
		}
		noPath(t, got, secret, missing)
	})
	for name, err := range map[string]error{
		"no path type": errors.New("plain"),
		"a bare errno": syscall.EACCES,
		"nil":          nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := filesafe.ReduceOSError(err); got != err {
				t.Errorf("ReduceOSError(%v) = %v, want it unchanged", err, got)
			}
		})
	}
}

// noPath fails t if errors.As reaches a path-rendering type in err, or if
// err's text holds one of the paths.
func noPath(t *testing.T, err error, paths ...string) {
	t.Helper()
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reaches a *fs.PathError in %q", err)
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		t.Errorf("errors.As reaches an *os.LinkError in %q", err)
	}
	if _, ok := errors.AsType[*os.SyscallError](err); ok {
		t.Errorf("errors.As reaches an *os.SyscallError in %q", err)
	}
	for _, p := range paths {
		if strings.Contains(err.Error(), p) {
			t.Errorf("%q holds the path %q", err, p)
		}
	}
}
