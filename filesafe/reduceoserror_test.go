package filesafe_test

import (
	"encoding/json"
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

// secret is a derived path; tenant-42 is the part no rendering may hold.
const secret = "/run/secrets/tenant-42/lock"

// fallback is the text of a reduced cause that matches no sentinel of the
// fixed table.
const fallback = "filesafe: operating-system error"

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

// fieldCause names no path in its text but holds one in a field.
type fieldCause struct{ Path string }

func (fieldCause) Error() string { return "lock held" }

func pathErr(cause error) error { return &fs.PathError{Op: "open", Path: secret, Err: cause} }

func TestReduceOSError_errno(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err, want error
		name      string
	}{
		{name: "a path error", err: pathErr(syscall.ENOENT), want: syscall.ENOENT},
		{name: "a syscall error", err: os.NewSyscallError("getwd", syscall.EACCES), want: syscall.EACCES},
		{name: "a wrapped path error", err: fmt.Errorf("load lock: %w", pathErr(syscall.EACCES)), want: syscall.EACCES},
		{name: "the first of a join", err: errors.Join(&os.LinkError{Op: "rename", Old: secret, New: secret + ".new", Err: syscall.EXDEV}, pathErr(syscall.ENOENT)), want: syscall.EXDEV},
		{name: "an errno inside the cause", err: pathErr(fmt.Errorf("x: %w", syscall.ENOENT)), want: syscall.ENOENT},
		{name: "a path type inside the cause", err: pathErr(&os.LinkError{Op: "link", Old: secret, New: secret, Err: syscall.EXDEV}), want: syscall.EXDEV},
		{name: "a path error behind an As method", err: pathAs{pe: &fs.PathError{Op: "stat", Path: secret, Err: syscall.ENOTDIR}}, want: syscall.ENOTDIR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(tc.err)
			if got != tc.want {
				t.Errorf("ReduceOSError(%q) = %#v, want %#v", tc.err, got, tc.want)
			}
			noPath(t, got)
		})
	}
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
			noPath(t, got)
		}
	})
}

func TestReduceOSError_cause_with_no_errno(t *testing.T) {
	t.Parallel()
	custom := errors.New("lock refused")
	sibling := "/var/tmp/tenant-42.tmp"
	nested := fs.ErrInvalid
	for range 40 {
		nested = &fs.PathError{Op: "open", Path: secret, Err: nested}
	}
	cases := []struct {
		err         error
		name, text  string
		match, miss []error
	}{
		{name: "fs.ErrInvalid", err: pathErr(fs.ErrInvalid), text: "invalid argument", match: []error{fs.ErrInvalid}, miss: []error{fs.ErrNotExist}},
		{name: "a wrapped fs.ErrInvalid", err: fmt.Errorf("load lock: %w", pathErr(fs.ErrInvalid)), text: "invalid argument", match: []error{fs.ErrInvalid}},
		{name: "a path type inside the cause", err: pathErr(fmt.Errorf("x: %w", &os.LinkError{Op: "link", Old: secret, New: secret, Err: fs.ErrInvalid})), text: "invalid argument", match: []error{fs.ErrInvalid}},
		{name: "an errno outside the first path type", err: errors.Join(syscall.EACCES, pathErr(fs.ErrInvalid), &os.LinkError{Op: "rename", Old: secret, New: secret, Err: syscall.EXDEV}), text: "invalid argument", match: []error{fs.ErrInvalid}, miss: []error{syscall.EACCES, syscall.EXDEV}},
		{name: "the first sentinel of the table decides", err: pathErr(errors.Join(fs.ErrNotExist, fs.ErrInvalid)), text: "invalid argument", match: []error{fs.ErrInvalid, fs.ErrNotExist}},
		{name: "a short name", err: &fs.PathError{Op: "open", Path: "file", Err: fs.ErrExist}, text: "file already exists", match: []error{fs.ErrExist}},
		{name: "forty nested path errors", err: nested, text: "invalid argument", match: []error{fs.ErrInvalid}},
		{name: "a cause matching no sentinel", err: pathErr(custom), text: fallback, match: []error{custom}, miss: []error{fs.ErrInvalid}},
		{name: "a cause repeating the path", err: pathErr(fmt.Errorf("resolve %s: %w", secret, custom)), text: fallback, match: []error{custom}},
		{name: "a cause quoting the path", err: &os.LinkError{Op: "rename", Old: `C:\ProgramData\tenant-42\lock`, New: `C:\x`, Err: fmt.Errorf("to %q: %w", `C:\ProgramData\tenant-42\lock`, fs.ErrExist)}, text: "file already exists", match: []error{fs.ErrExist}},
		{name: "a cause holding the path in a field", err: pathErr(fieldCause{Path: secret}), text: fallback},
		{name: "a path named by a dropped sibling", err: errors.Join(pathErr(fmt.Errorf("cleanup of %s: %w", sibling, custom)), &fs.PathError{Op: "remove", Path: sibling, Err: syscall.ENOENT}), text: fallback, match: []error{custom}, miss: []error{syscall.ENOENT}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(tc.err)
			if got == nil || got.Error() != tc.text {
				t.Errorf("ReduceOSError(%q) = %v, want the text %q", tc.err, got, tc.text)
			}
			for _, target := range tc.match {
				if !errors.Is(got, target) {
					t.Errorf("errors.Is(ReduceOSError(%q), %v) = false, want true", tc.err, target)
				}
			}
			for _, target := range tc.miss {
				if errors.Is(got, target) {
					t.Errorf("errors.Is(ReduceOSError(%q), %v) = true, want false", tc.err, target)
				}
			}
			if _, ok := errors.AsType[fieldCause](got); ok {
				t.Errorf("errors.As reaches the cause's own type in %v", got)
			}
			noPath(t, got)
		})
	}
	// Each text is the sentinel's own: a caller matching the text of a
	// reduced fs.ErrInvalid still reads "invalid argument".
	for _, sentinel := range []error{fs.ErrInvalid, fs.ErrPermission, fs.ErrExist, fs.ErrNotExist, fs.ErrClosed, errors.ErrUnsupported, os.ErrDeadlineExceeded} {
		t.Run("the text of "+sentinel.Error(), func(t *testing.T) {
			t.Parallel()
			got := filesafe.ReduceOSError(pathErr(fmt.Errorf("x: %w", sentinel)))
			if got == nil || got.Error() != sentinel.Error() || !errors.Is(got, sentinel) {
				t.Errorf("ReduceOSError over %v = %v, want its text and a match", sentinel, got)
			}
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
		if got == nil || got.Error() != fallback || !errors.Is(got, cause) {
			t.Errorf("ReduceOSError(%q) = %v, want the text %q and a match of its cause", escapeErr, got, fallback)
		}
		noPath(t, got)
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
			if got == nil || got.Error() != fallback || errors.Is(got, fs.ErrInvalid) {
				t.Errorf("ReduceOSError = %v, want the text %q matching no sentinel", got, fallback)
			}
			noPath(t, got)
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

// noPath fails t if errors.As reaches a path type or err unwraps at all, or
// if a rendering of err holds tenant-42.
func noPath(t *testing.T, err error) {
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
	if _, ok := err.(interface{ Unwrap() error }); ok {
		t.Errorf("%v has an Unwrap method", err)
	}
	if _, ok := err.(interface{ Unwrap() []error }); ok {
		t.Errorf("%v has an Unwrap method", err)
	}
	js, jsErr := json.Marshal(err)
	if jsErr != nil {
		t.Errorf("json.Marshal(%v): %v", err, jsErr)
	}
	for _, s := range []string{fmt.Sprint(err), fmt.Sprintf("%q", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), string(js)} {
		if strings.Contains(s, "tenant-42") {
			t.Errorf("a rendering of the reduced error holds the path: %s", s)
		}
	}
}
