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
// paths sealed derives from the key file's (security.md "Secrets"): a real
// failure at the lock file, the rotation directory, the record in it and a
// write's temporary file each answers an *Error that matches its class and
// errno through errors.Is, while no *fs.PathError, *os.LinkError or
// filesafe.FailedName reaches the derived path and no rendering prints the
// key directory.
func TestDerivedPathsUnreachable(t *testing.T) {
	for name, tc := range map[string]struct {
		run func(t *testing.T, path string) error
		is  []error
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
			is: []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular},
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
			is: []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory},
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
			is: []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular},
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
			is: []error{syscall.EROFS},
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
			is: []error{ErrNotDurable, syscall.EIO},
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
			if _, ok := errors.AsType[*Error](err); !ok {
				t.Errorf("%v holds no *Error", err)
			}
			if paths := reachablePaths(err); len(paths) != 0 {
				t.Errorf("%v reaches the paths %q, want none", err, paths)
			}
			checkRenderings(t, err, dir)
		})
	}
}

// mkdirAt makes a private directory at path.
func mkdirAt(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}
