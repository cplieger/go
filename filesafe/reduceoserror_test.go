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

const secret = "/run/secrets/tenant-42/lock"

// pathAs hands errors.As a *fs.PathError that is not in its Unwrap tree.
type pathAs struct{ pe *fs.PathError }

func (pathAs) Error() string { return "as" }

func (e pathAs) As(target any) bool {
	p, ok := target.(**fs.PathError)
	if ok {
		*p = e.pe
	}
	return ok
}

// loopAs hands errors.As a new *fs.PathError wrapping itself on every call.
type loopAs struct{}

func (loopAs) Error() string { return "loop" }

func (loopAs) As(target any) bool {
	p, ok := target.(**fs.PathError)
	if ok {
		*p = &fs.PathError{Op: "stat", Path: secret, Err: loopAs{}}
	}
	return ok
}

func pathErr(cause error) error { return &fs.PathError{Op: "open", Path: secret, Err: cause} }

func TestReduceOSError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err, want error
		name      string
	}{
		{name: "a path error", err: pathErr(syscall.ENOENT), want: syscall.ENOENT},
		{name: "a syscall error", err: os.NewSyscallError("getwd", syscall.EACCES), want: syscall.EACCES},
		{name: "a cause that is not an errno", err: pathErr(fs.ErrInvalid), want: fs.ErrInvalid},
		{name: "a wrapped path error", err: fmt.Errorf("load lock: %w", pathErr(syscall.EACCES)), want: syscall.EACCES},
		{name: "a wrapped cause that is not an errno", err: fmt.Errorf("load lock: %w", pathErr(fs.ErrInvalid)), want: fs.ErrInvalid},
		{name: "the first of a join", err: errors.Join(&os.LinkError{Op: "rename", Old: secret, New: secret + ".new", Err: syscall.EXDEV}, pathErr(syscall.ENOENT)), want: syscall.EXDEV},
		{name: "a bare errno before a path error", err: errors.Join(syscall.EACCES, pathErr(fs.ErrInvalid)), want: fs.ErrInvalid},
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
			noPath(t, got, secret)
		})
	}
	t.Run("an os.Root refusal", func(t *testing.T) {
		t.Parallel()
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		_, escapeErr := root.Open("../tenant-42")
		cause := errors.Unwrap(escapeErr)
		if _, isErrno := errors.AsType[syscall.Errno](cause); cause == nil || isErrno {
			t.Fatalf("os.Root.Open(..) = %v, want a path error over a cause that is no errno", escapeErr)
		}
		got := filesafe.ReduceOSError(escapeErr)
		if got != cause {
			t.Errorf("ReduceOSError(%q) = %#v, want its cause %#v", escapeErr, got, cause)
		}
		noPath(t, got, "tenant-42")
	})
	// A real failure carries the platform's own errno, which on Windows is
	// not syscall.ENOENT.
	t.Run("a failed open and rename", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "tenant-42")
		_, openErr := os.Open(missing)
		for _, err := range []error{openErr, os.Rename(missing, missing+".new")} {
			got := filesafe.ReduceOSError(err)
			if _, ok := got.(syscall.Errno); !ok || !errors.Is(got, fs.ErrNotExist) {
				t.Errorf("ReduceOSError(%q) = %#v, want an errno matching fs.ErrNotExist", err, got)
			}
			noPath(t, got, missing)
		}
	})
	t.Run("a cause whose text repeats the path", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ err, want error }{
			{err: pathErr(fmt.Errorf("resolve %s: %w", secret, fs.ErrInvalid)), want: fs.ErrInvalid},
			{err: &os.LinkError{Op: "rename", Old: "/tmp/x", New: secret, Err: fmt.Errorf("to %s: %w", secret, fs.ErrExist)}, want: fs.ErrExist},
		} {
			got := filesafe.ReduceOSError(tc.err)
			if !errors.Is(got, tc.want) {
				t.Errorf("ReduceOSError(%q) = %v, want it to match %v", tc.err, got, tc.want)
			}
			if errors.Unwrap(got) != nil {
				t.Errorf("ReduceOSError(%q) unwraps to %v, want nothing errors.As could reach", tc.err, errors.Unwrap(got))
			}
			noPath(t, got, secret)
		}
	})
	for name, err := range map[string]error{
		"a path error with no cause": &fs.PathError{Op: "open", Path: secret},
		"a nil path error":           (*fs.PathError)(nil),
		"a nil link error behind %w": fmt.Errorf("x: %w", (*os.LinkError)(nil)),
		"an As method that sets nil": pathAs{},
		"an As method that loops":    loopAs{},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(err)
			if got == nil {
				t.Fatal("ReduceOSError = nil, want an error")
			}
			noPath(t, got, secret)
		})
	}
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

func noPath(t *testing.T, err error, path string) {
	t.Helper()
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reaches a *fs.PathError in %v", err)
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		t.Errorf("errors.As reaches an *os.LinkError in %v", err)
	}
	if _, ok := errors.AsType[*os.SyscallError](err); ok {
		t.Errorf("errors.As reaches an *os.SyscallError in %v", err)
	}
	if strings.Contains(fmt.Sprint(err), path) {
		t.Errorf("%q holds the path %q", err, path)
	}
}
