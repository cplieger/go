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
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/filesafe/filesafetest"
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

// checkOwnPaths fails when a caller can read out of err a path other than
// one of own, the key file's path and its directory, which the caller passed:
// an OS error at a path sealed derived is reduced to its sentinels and errnos
// before it is wrapped.
func checkOwnPaths(t *testing.T, err error, own ...string) {
	t.Helper()
	for _, p := range reachablePaths(err) {
		if !slices.Contains(own, p) {
			t.Errorf("%v reaches the path %q, want only %q", err, p, own)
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
	const relPath = "keys/sealing.key" // the one row's caller passes a relative path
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
			"the key directory another user's", pathErr(keyDirAt(dir), fmt.Errorf("%w: %s", filesafe.ErrNotOwned, dir)),
			[]error{ErrUnsafeKeyFile, filesafe.ErrNotOwned},
			"",
			"sealed: key file not private: key directory: not owned by the effective uid",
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
			"sealed: key file changed: key directory: missing: " + syscall.ENOENT.Error(),
		},
		{
			"the key directory's parent not synced", dirErr(keyDirAt(dir), fmt.Errorf("%w: %w", filesafe.ErrParentNotSynced, pathErrOf("sync", "/run/secrets/tenant-7f3a", syscall.EIO))),
			[]error{ErrNotDurable, filesafe.ErrParentNotSynced, syscall.EIO},
			"",
			"sealed: key file write not durable: key directory: parent directory not synced",
		},
		{
			"the key directory's parent unreadable", dirErr(keyDirAt(dir), pathErrOf("open", "/run/secrets/tenant-7f3a", syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			"",
			"sealed: key directory: " + syscall.EACCES.Error(),
		},
		{
			"a key directory cause that links another name", dirErr(keyDirAt(dir), &os.LinkError{Op: "rename", Old: dir + ".tmp", New: dir, Err: syscall.EXDEV}),
			[]error{syscall.EXDEV},
			"",
			"sealed: key directory: " + syscall.EXDEV.Error(),
		},
		{
			"the key directory refused", dirErr(keyDirAt(dir), pathErrOf("mkdir", dir, syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			dir,
			"sealed: key directory: " + syscall.EACCES.Error(),
		},
		{
			"the key file unreadable", pathErr(keyFileAt(path), pathErrOf("open", path, syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			path,
			"sealed: key file: " + syscall.EACCES.Error(),
		},
		{
			"a read-only filesystem", keyWriteAt(path).err(nil, "", filesafetest.WriteError(filesafe.PhaseTempCreate, pathErrOf("open", dir+"/.atomicfile-1.tmp", syscall.EROFS))),
			[]error{syscall.EROFS},
			"",
			"sealed: key file: " + syscall.EROFS.Error(),
		},
		{
			"a mode the filesystem did not store", keyFileAt(path).err(nil, "", fmt.Errorf("%w: %s", filesafe.ErrModeNotStored, path)),
			[]error{filesafe.ErrModeNotStored},
			"",
			"sealed: key file: the filesystem did not store the mode",
		},
		{
			"another user's key file", keyFileAt(path).err(ErrUnsafeKeyFile, "owned by uid 1000, not the effective uid 0", nil),
			[]error{ErrUnsafeKeyFile},
			"",
			"sealed: key file not private: owned by uid 1000, not the effective uid 0",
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
			"a relative path", openErr(t, relPath),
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
			"the lock file refused for permission", pathErr(lockFileAt(lockPath), pathErrOf("open", lockPath, syscall.EACCES)),
			[]error{fs.ErrPermission, syscall.EACCES},
			"",
			"sealed: lock file: " + syscall.EACCES.Error(),
		},
		{
			"a rotation record unreadable", (&rotationDir{path: path + rotationSuffix}).at(recordName).err(nil, "", pathErrOf("open", path+rotationSuffix+"/"+recordName, syscall.EIO)),
			[]error{syscall.EIO},
			"",
			"sealed: rotation directory: record: " + syscall.EIO.Error(),
		},
		{
			"a rename that failed", keyWriteAt(path).err(ErrNotDurable, "", filesafetest.WriteError(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: dir + "/.atomicfile-2.tmp", New: path, Err: syscall.EIO})),
			[]error{ErrNotDurable, syscall.EIO},
			"",
			"sealed: key file write not durable: " + syscall.EIO.Error(),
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
			checkOwnPaths(t, tc.err, path, dir, relPath)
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

// TestReduceKeepsEveryErrno checks that a reduced cause joining two
// failures, a directory check's and a lookup's, matches both errnos, and
// that editing the list its Unwrap returns changes no later match.
func TestReduceKeepsEveryErrno(t *testing.T) {
	err := reduce(fmt.Errorf("%w: %w",
		&fs.PathError{Op: "stat", Path: "/run/secrets/tenant-7f3a/keys", Err: syscall.ENOTDIR},
		&fs.PathError{Op: "open", Path: "/run/secrets/tenant-7f3a/keys/sealing.key.lock", Err: syscall.EACCES}))
	for _, want := range []error{fs.ErrPermission, syscall.ENOTDIR, syscall.EACCES} {
		if !errors.Is(err, want) {
			t.Errorf("%v does not match %v", err, want)
		}
	}
	if paths := reachablePaths(err); len(paths) != 0 {
		t.Errorf("%v reaches the paths %q, want none", err, paths)
	}
	u, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("%T has no Unwrap() []error", err)
	}
	clear(u.Unwrap())
	if !errors.Is(err, syscall.EACCES) {
		t.Errorf("%v no longer matches EACCES once its Unwrap list is cleared", err)
	}
	// reduce keeps the sentinels of kept each errno matches, in kept's order,
	// then the errnos: Windows' ENOTDIR (ERROR_PATH_NOT_FOUND) also matches
	// fs.ErrNotExist.
	want := fs.ErrPermission.Error() + ": " + syscall.ENOTDIR.Error() + ": " + syscall.EACCES.Error()
	if errors.Is(syscall.ENOTDIR, fs.ErrNotExist) {
		want = fs.ErrNotExist.Error() + ": " + want
	}
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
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
