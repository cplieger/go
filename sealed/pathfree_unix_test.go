//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/filesafe/filesafetest"
)

// TestDerivedPathsUnreachable is the canary for the path-free rule on the
// paths sealed derives from the key file's: a real
// failure at the lock file, the rotation directory, the record in it and a
// write's temporary file each answers an *Error that matches its class and
// errno through errors.Is, while no *fs.PathError, *os.LinkError or
// filesafe.FailedName reaches the derived path and no rendering prints the
// key directory.
func TestDerivedPathsUnreachable(t *testing.T) {
	for name, tc := range map[string]struct {
		run  func(t *testing.T, path string) error
		file string
		is   []error
	}{
		"a lock file that is a directory": {
			run: func(t *testing.T, path string) error {
				writeKeyFile(t, filepath.Dir(path), "not a key file\n", 0o600)
				mkdirAt(t, path+lockSuffix)
				f, err := OpenKeyFile(t.Context(), path)
				if f != nil {
					t.Cleanup(func() { _ = f.Close() })
				}
				return err
			},
			file: fileLock,
			is:   []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular},
		},
		"a rotation directory that is a file": {
			run: func(t *testing.T, path string) error {
				f := createKeyFile(t, path)
				if err := os.WriteFile(path+rotationSuffix, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := f.openRotationDir(true)
				return err
			},
			file: fileRotation,
			is:   []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory},
		},
		"a rotation record that is a directory": {
			run: func(t *testing.T, path string) error {
				f := createKeyFile(t, path)
				d, err := f.openRotationDir(true)
				if err != nil {
					t.Fatalf("openRotationDir: %v", err)
				}
				t.Cleanup(d.Close)
				mkdirAt(t, filepath.Join(path+rotationSuffix, recordName))
				_, _, err = d.readRecord(t.Context())
				return err
			},
			file: fileRotation,
			is:   []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular},
		},
		"a write whose temporary file fails": {
			run: func(t *testing.T, path string) error {
				f := openKeyless(t, path)
				temp := filepath.Join(filepath.Dir(path), ".atomicfile-7.tmp")
				stubWriteFile(t, func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
					return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseTempCreate, &fs.PathError{Op: "open", Path: temp, Err: syscall.EROFS})
				})
				return f.Create(t.Context())
			},
			file: fileKey,
			is:   []error{syscall.EROFS},
		},
		"a rename that fails": {
			run: func(t *testing.T, path string) error {
				f := openKeyless(t, path)
				temp := filepath.Join(filepath.Dir(path), ".atomicfile-8.tmp")
				stubWriteFile(t, func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
					return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseRename, &os.LinkError{Op: "rename", Old: temp, New: path, Err: syscall.EIO})
				})
				return f.Create(t.Context())
			},
			file: fileKey,
			is:   []error{ErrNotDurable, syscall.EIO},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			err := tc.run(t, filepath.Join(dir, "sealing.key"))
			if err == nil {
				t.Fatal("nil error, want a refusal")
			}
			for _, want := range tc.is {
				if !errors.Is(err, want) {
					t.Errorf("%v does not match %v", err, want)
				}
			}
			if e, ok := errors.AsType[*Error](err); !ok || e.File != tc.file {
				t.Errorf("%v: errors.As *Error = %v, %v; want File %q", err, e, ok, tc.file)
			}
			if paths := reachablePaths(err); len(paths) != 0 {
				t.Errorf("%v reaches the paths %q, want none", err, paths)
			}
			checkRenderings(t, err, dir)
			checkRenderings(t, err, ".atomicfile-")
			checkRenderings(t, err, lockSuffix)
		})
	}
}

// TestKeyWriteCheckKeepsOwnPath checks the other side of the rule: a write
// that fails on its check of the key file itself, before any temporary file,
// keeps the caller's own path behind errors.As.
func TestKeyWriteCheckKeepsOwnPath(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := openKeyless(t, path)
	stubWriteFile(t, func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
		return filesafe.Result{}, &fs.PathError{Op: "lstat", Path: path, Err: syscall.EACCES}
	})
	err := f.Create(t.Context())
	if !errors.Is(err, syscall.EACCES) {
		t.Errorf("%v does not match EACCES", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != path {
		t.Errorf("errors.As *fs.PathError = %v, %v; want Path %s", pe, ok, path)
	}
}

// TestKeyDirGoneKeepsOwnCause checks that a key directory found gone keeps
// the caller's own step error behind errors.As: only the lease step's is
// reduced before it gets here.
func TestKeyDirGoneKeepsOwnCause(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	path := filepath.Join(dir, "sealing.key")
	step := &fs.PathError{Op: "openat", Path: dir, Err: syscall.ENOENT}
	err := keyDirGone(path, step)
	if !errors.Is(err, ErrKeyFileChanged) {
		t.Errorf("%v does not match ErrKeyFileChanged", err)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe != step {
		t.Errorf("errors.As *fs.PathError = %v, %v; want the step's own %v", pe, ok, step)
	}
}

// TestErrorHasNoPath checks that *Error answers no Path, so no path accessor
// comes back unnoticed.
func TestErrorHasNoPath(t *testing.T) {
	if _, ok := any(&Error{}).(interface{ Path() string }); ok {
		t.Error("*Error has a Path method")
	}
}

// mkdirAt makes a private directory at path.
func mkdirAt(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}
