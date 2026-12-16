package sealed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/filesafe/filesafetest"
)

// reachablePaths returns every path a caller can read out of err's tree:
// each *fs.PathError's Path, each *os.LinkError's Old and New, and each name
// filesafe.FailedName finds, in Unwrap order.
func reachablePaths(err error) []string {
	var out []string
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case *fs.PathError:
			out = append(out, e.Path)
		case *os.LinkError:
			out = append(out, e.Old, e.New)
		}
		if name, ok := filesafe.FailedName(err); ok {
			out = append(out, name)
		}
		switch u := err.(type) {
		case interface{ Unwrap() []error }:
			for _, c := range u.Unwrap() {
				walk(c)
			}
		case interface{ Unwrap() error }:
			if c := u.Unwrap(); c != nil {
				walk(c)
			}
		}
	}
	walk(err)
	return out
}

// derivedPath reports whether p is a path sealed derives from the key file's
// own: the lock file, the rotation directory or a file in it, or a write's
// temporary file.
func derivedPath(p string) bool {
	return strings.Contains(p, lockSuffix) || strings.Contains(p, rotationSuffix) || strings.Contains(p, ".atomicfile-")
}

// checkNoDerivedPath fails when a caller can read a derived path out of err
// (security.md "Secrets": a derived path's OS error is reduced to its class
// and errno before it is wrapped).
func checkNoDerivedPath(t *testing.T, err error) {
	t.Helper()
	for _, p := range reachablePaths(err) {
		if derivedPath(p) {
			t.Errorf("%v reaches the derived path %q", err, p)
		}
	}
}

// TestErrorPathFree builds each error the package maps from a cause that
// names a path, as its mappers do, and checks that errors.Is matches every
// class a consumer branches on (each arm of a caller mapping ErrUnsafeKeyFile,
// ErrKeyFileFormat, ErrKeyFileInUse, ErrKeyFileChanged, ErrNotDurable,
// fs.ErrPermission, syscall.EROFS, filesafe.ErrModeNotStored and
// context.DeadlineExceeded), that errors.As reaches an *fs.PathError only
// where it names the caller's own path, the key file's or its directory's,
// that no derived path is reachable, and that the message is exactly the
// class, the file and the reason.
func TestErrorPathFree(t *testing.T) {
	const dir = "/run/secrets/tenant-7f3a/keys"
	const path = dir + "/sealing.key"
	const lockPath = path + lockSuffix
	pathErrOf := func(op, name string, errno syscall.Errno) error {
		return &fs.PathError{Op: op, Path: name, Err: errno}
	}
	formatErr := func() error {
		_, err := parseKeyFile(keyFileAt(path), []byte("not a key file\n"))
		return err
	}
	for _, tc := range []struct {
		name   string
		err    error
		is     []error
		osPath string // the *fs.PathError's Path errors.As reaches, "" for none
		msg    string
	}{
		{
			"the key directory open to group", pathErr(keyDirAt(dir), fmt.Errorf("%w: %s (mode 0770)", filesafe.ErrModeTooOpen, dir)),
			[]error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen},
			"",
			"sealed: key file not private: key directory: mode grants group or other access",
		},
		{
			"not a key file", formatErr(),
			[]error{ErrKeyFileFormat},
			"",
			"sealed: not a key file this release reads: line 1: not a key file version line",
		},
		{
			"the lease held past the deadline", leaseErr(lockPath, fmt.Errorf("%w: %s: %w", filesafe.ErrLeaseHeld, lockPath, context.DeadlineExceeded)),
			[]error{ErrKeyFileInUse, filesafe.ErrLeaseHeld, context.DeadlineExceeded},
			"",
			"sealed: key file in use: lock file: lease held by another holder",
		},
		{
			"the key directory gone", movedErr(path, pathErr(keyDirAt(dir), pathErrOf("lstat", dir, syscall.ENOENT))),
			[]error{ErrKeyFileChanged, fs.ErrNotExist},
			dir,
			"sealed: key file changed: key directory: missing: no such file or directory",
		},
		{
			"the key directory's parent not synced", dirErr(keyDirAt(dir), fmt.Errorf("%w: %w", filesafe.ErrParentNotSynced, pathErrOf("sync", "/run/secrets/tenant-7f3a", syscall.EIO))),
			[]error{ErrNotDurable, filesafe.ErrParentNotSynced, syscall.EIO},
			"/run/secrets/tenant-7f3a",
			"sealed: key file write not durable: key directory: parent directory not synced",
		},
		{
			"the key file unreadable", pathErr(keyFileAt(path), pathErrOf("open", path, syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			path,
			"sealed: key file: permission denied",
		},
		{
			"a read-only filesystem", keyWriteAt(path).err(nil, "", filesafetest.WriteError(filesafe.PhaseTempCreate, pathErrOf("open", dir+"/.atomicfile-1.tmp", syscall.EROFS))),
			[]error{syscall.EROFS},
			"",
			"sealed: key file: read-only file system",
		},
		{
			"a mode the filesystem did not store", keyFileAt(path).err(nil, "", fmt.Errorf("%w: %s", filesafe.ErrModeNotStored, path)),
			[]error{filesafe.ErrModeNotStored},
			"",
			"sealed: key file: the filesystem did not store the mode",
		},
		{
			"a key file at mode 0644", keyFileAt(path).err(ErrUnsafeKeyFile, "mode 0644, want 0600 or narrower", nil),
			[]error{ErrUnsafeKeyFile},
			"",
			"sealed: key file not private: mode 0644, want 0600 or narrower",
		},
		{
			"a copy that does not match", (&rotationDir{path: path + rotationSuffix}).at("after-1").err(ErrCopyMismatch, "missing", nil),
			[]error{ErrCopyMismatch},
			"",
			"sealed: key file copy does not match: rotation directory: copy after-1: missing",
		},
		{
			"a refusal under another class", fmt.Errorf("%w: %w", ErrKeyExists, pathErr(keyFileAt(path), filesafe.ErrSymlinkTarget)),
			[]error{ErrKeyExists, ErrUnsafeKeyFile, filesafe.ErrSymlinkTarget},
			"",
			"sealed: key file exists: sealed: key file not private: a symlink",
		},
		{
			"a relative path", openErr(t, "keys/sealing.key"),
			[]error{filesafe.ErrUnsafePath},
			"",
			"sealed: key file: not absolute: unsafe path",
		},
		{
			"a path holding a NUL byte", openErr(t, path+"\x00"),
			[]error{filesafe.ErrUnsafePath},
			"",
			"sealed: key file: contains a NUL byte: unsafe path",
		},
		{
			"the lock file refused for permission", leaseErr(lockPath, pathErrOf("open", lockPath, syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			"",
			"sealed: lock file: permission denied",
		},
		{
			"a rotation record unreadable", (&rotationDir{path: path + rotationSuffix}).at(recordName).err(nil, "", pathErrOf("open", path+rotationSuffix+"/"+recordName, syscall.EIO)),
			[]error{syscall.EIO},
			"",
			"sealed: rotation directory: record: input/output error",
		},
		{
			"a rename that failed", keyWriteAt(path).err(ErrNotDurable, "", filesafetest.WriteError(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: dir + "/.atomicfile-2.tmp", New: path, Err: syscall.EIO})),
			[]error{ErrNotDurable, syscall.EIO},
			"",
			"sealed: key file write not durable: input/output error",
		},
		{
			"a call Close overtook", (&KeyFile{path: path}).closedErr(),
			[]error{errClosed, fs.ErrClosed},
			"",
			"sealed: key file: file already closed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, want := range tc.is {
				if !errors.Is(tc.err, want) {
					t.Errorf("%v does not match %v", tc.err, want)
				}
			}
			if got := tc.err.Error(); got != tc.msg {
				t.Errorf("Error() = %q, want %q", got, tc.msg)
			}
			if _, ok := errors.AsType[*Error](tc.err); !ok {
				t.Errorf("errors.As *Error found none in %v", tc.err)
			}
			checkNoDerivedPath(t, tc.err)
			pe, ok := errors.AsType[*fs.PathError](tc.err)
			switch {
			case tc.osPath == "" && ok:
				t.Errorf("errors.As *fs.PathError = %v, want none", pe)
			case tc.osPath != "" && (!ok || pe.Path != tc.osPath):
				t.Errorf("errors.As *fs.PathError = %v, %v; want Path %s", pe, ok, tc.osPath)
			}
			checkRenderings(t, tc.err, "/run/secrets")
			checkRenderings(t, tc.err, "sealing.key")
		})
	}
}

// openErr is OpenKeyFile's refusal of path.
func openErr(t *testing.T, path string) error {
	t.Helper()
	f, err := OpenKeyFile(t.Context(), path)
	if f != nil || err == nil {
		t.Fatalf("OpenKeyFile(%q) = %v, %v; want a refusal", path, f, err)
	}
	return err
}

// checkRenderings checks that no fmt verb, encoding/json or slog handler
// given err or its *Error, as a pointer or a value, prints secret.
func checkRenderings(t *testing.T, err error, secret string) {
	t.Helper()
	values := []any{err}
	if e, ok := errors.AsType[*Error](err); ok {
		values = append(values, e, *e)
	}
	for i, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, secret) {
				t.Errorf("value %d: %s renders %q", i, verb, got)
			}
		}
		if b, jerr := json.Marshal(v); jerr != nil || bytes.Contains(b, []byte(secret)) {
			t.Errorf("value %d: json.Marshal = %s, %v", i, b, jerr)
		}
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Error("refused", "err", v)
		slog.New(slog.NewJSONHandler(&buf, nil)).Error("refused", "err", v)
		if strings.Contains(buf.String(), secret) {
			t.Errorf("value %d: slog renders %q", i, buf.String())
		}
	}
}

// TestErrorZero checks the zero *Error's message and Unwrap, and that a
// reason this package cannot name renders no cause text.
func TestErrorZero(t *testing.T) {
	var e Error
	if got := e.Error(); got != "sealed" {
		t.Errorf("zero Error() = %q", got)
	}
	if len(e.Unwrap()) != 0 {
		t.Errorf("zero Unwrap = %v; want empty", e.Unwrap())
	}
	foreign := keyDirAt("/k").err(nil, "", errors.New("lstat /k: who knows"))
	if got := foreign.Error(); got != "sealed: key directory" {
		t.Errorf("Error() = %q, want the file alone", got)
	}
}
