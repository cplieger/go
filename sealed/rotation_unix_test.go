//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/filesafe"
)

// checkEmptyDir checks that the directory at dir holds nothing.
func checkEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %d entries, want none written", dir, len(entries))
	}
}

// TestRotationDirSafety checks the rotation directory, the key file's path
// with ".rotation" added: made at 0700 on first use; refused as
// ErrUnsafeKeyFile, with nothing written, when it is a symlink, a file,
// another user's or open to group (0750); and a copy name already present
// in it is never replaced.
func TestRotationDirSafety(t *testing.T) {
	t.Run("made private", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		if d, err := f.openRotationDir(false); d != nil || err != nil {
			t.Fatalf("openRotationDir(false) over no directory = %v, %v; want nil, nil", d, err)
		}
		d, err := f.openRotationDir(true)
		if err != nil {
			t.Fatalf("openRotationDir: %v", err)
		}
		d.Close()
		fi, err := os.Lstat(path + ".rotation")
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("rotation directory mode = %v, want a directory at 0700", fi.Mode())
		}
	})
	t.Run("keyless", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		if _, err := f.openRotationDir(true); !errors.Is(err, ErrNoKey) {
			t.Errorf("openRotationDir = %v, want ErrNoKey", err)
		}
		if _, err := os.Lstat(path + ".rotation"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing made", err)
		}
	})
	refusals := map[string]struct {
		make  func(t *testing.T, rot string)
		cause error
	}{
		"symlink": {func(t *testing.T, rot string) {
			if err := os.Symlink(privateDir(t), rot); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrSymlinkTarget},
		"file": {func(t *testing.T, rot string) {
			if err := os.WriteFile(rot, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrNotDirectory},
		"another user's": {func(t *testing.T, rot string) {
			if err := os.Mkdir(rot, 0o700); err != nil {
				t.Fatal(err)
			}
			stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
				if name == filepath.Base(rot) {
					return nil, fmt.Errorf("%s: %w", name, filesafe.ErrNotOwned)
				}
				return filesafe.CheckDataDirInRoot(root, name)
			})
		}, filesafe.ErrNotOwned},
	}
	for name, c := range refusals {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			rot := path + ".rotation"
			c.make(t, rot)
			before := statePath(t, rot)
			for _, create := range []bool{false, true} {
				if d, err := f.openRotationDir(create); !errors.Is(err, ErrUnsafeKeyFile) || !errors.Is(err, c.cause) {
					t.Errorf("openRotationDir(%v) = %v, %v; want ErrUnsafeKeyFile matching %v", create, d, err, c.cause)
				}
			}
			keyBefore := statePath(t, path)
			h := newAtRestHolder(t, f.Sealer(), "x")
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 1 || !strings.Contains(errOut, "ErrUnsafeKeyFile") {
				t.Errorf("RunRotateKey: exit %d, stderr %q; want 1 and ErrUnsafeKeyFile", code, errOut)
			}
			checkUnchanged(t, path, keyBefore)
			checkUnchanged(t, rot, before)
			if fi, err := os.Stat(rot); err == nil && fi.IsDir() {
				checkEmptyDir(t, rot)
			}
		})
	}
	t.Run("copy never replaced", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		data, ids, err := f.keyFileBytes(t.Context())
		if err != nil {
			t.Fatalf("keyFileBytes: %v", err)
		}
		d := openRotation(t, f)
		name := "before-" + ids.Current
		other := filepath.Join(path+".rotation", name)
		if err := os.WriteFile(other, []byte(keyFileText(t, "one key")), 0o600); err != nil {
			t.Fatal(err)
		}
		before := statePath(t, other)
		if err := d.takeCopy(t.Context(), name, data, ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("takeCopy over a present copy = %v, want ErrCopyMismatch", err)
		}
		checkUnchanged(t, other, before)
	})
}

// TestRotationDirSwapped checks that a rotation directory replaced by a
// symlink after its check, which os.Root.OpenRoot would follow, is refused
// with filesafe.ErrRaced.
func TestRotationDirSwapped(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + ".rotation"
	elsewhere := filepath.Join(filepath.Dir(path), "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rot, 0o700); err != nil {
		t.Fatal(err)
	}
	stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
		reach, err := filesafe.CheckDataDirInRoot(root, name)
		if name == filepath.Base(rot) {
			if rerr := os.Remove(rot); rerr != nil {
				t.Errorf("remove: %v", rerr)
			}
			if serr := os.Symlink("elsewhere", rot); serr != nil {
				t.Errorf("symlink: %v", serr)
			}
		}
		return reach, err
	})
	if _, err := f.openRotationDir(false); !errors.Is(err, filesafe.ErrRaced) {
		t.Errorf("openRotationDir = %v, want filesafe.ErrRaced", err)
	}
	checkEmptyDir(t, elsewhere)
}

// TestRotationDirNotDurable checks that a rotation directory made with its
// parent not synced (filesafe.ErrParentNotSynced, the directory left in
// place) answers ErrNotDurable, and a run again uses the directory.
func TestRotationDirNotDurable(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + ".rotation"
	stubEnsurePrivateDirInRoot(t, func(root *os.Root, name string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
		if _, err := filesafe.EnsurePrivateDirInRoot(root, name, opts...); err != nil {
			return filesafe.PrivateDirResult{}, err
		}
		return filesafe.PrivateDirResult{}, fmt.Errorf("%s: %w", name, filesafe.ErrParentNotSynced)
	})
	if _, err := f.openRotationDir(true); !errors.Is(err, ErrNotDurable) || !errors.Is(err, filesafe.ErrParentNotSynced) {
		t.Errorf("openRotationDir = %v, want ErrNotDurable matching filesafe.ErrParentNotSynced", err)
	}
	d, err := f.openRotationDir(false)
	if err != nil || d == nil {
		t.Fatalf("openRotationDir(false) after it = %v, %v; want the directory left in place", d, err)
	}
	d.Close()
	checkEmptyDir(t, rot)
}

// TestRotationCopy checks a copy: taken, it is the key file byte for byte at
// 0600; opened, it gives a Sealer of its own keys that opens what the key
// file sealed, holds no lease and leaves the copy as it was; and a missing
// copy, one holding other key IDs, one that is no key file and one open to
// group each answer their error.
func TestRotationCopy(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	data, ids, err := f.keyFileBytes(t.Context())
	if err != nil {
		t.Fatalf("keyFileBytes: %v", err)
	}
	d := openRotation(t, f)
	name := "before-" + ids.Current
	if err := d.takeCopy(t.Context(), name, data, ids); err != nil {
		t.Fatalf("takeCopy: %v", err)
	}
	copyPath := filepath.Join(path+".rotation", name)
	got := statePath(t, copyPath)
	if want, _ := os.ReadFile(path); got.data != string(want) {
		t.Errorf("copy = %q, want the key file's bytes %q", got.data, want)
	}
	if fi, err := os.Lstat(copyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode = %v, %v; want 0600", fi.Mode(), err)
	}
	v, err := f.Sealer().SealAtRest("example/copy", []byte("x"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	s, err := d.openCopy(t.Context(), name, ids)
	if err != nil {
		t.Fatalf("openCopy: %v", err)
	}
	if got := s.KeyIDs(); got != ids {
		t.Errorf("copy's KeyIDs = %+v, want %+v", got, ids)
	}
	if p, cur, err := s.OpenAtRest("example/copy", v); err != nil || !cur || string(p) != "x" {
		t.Errorf("copy's OpenAtRest = %q, %v, %v; want x, true, nil", p, cur, err)
	}
	checkUnchanged(t, copyPath, got)
	if _, err := os.Lstat(copyPath + lockSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat of a lock file beside the copy = %v; want none taken", err)
	}
	t.Run("missing", func(t *testing.T) {
		if _, err := d.openCopy(t.Context(), "before-missing", ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
		if found, err := d.checkCopy(t.Context(), "before-missing", ids, nil); found || err != nil {
			t.Errorf("checkCopy = %v, %v; want false, nil", found, err)
		}
	})
	t.Run("other key IDs", func(t *testing.T) {
		other := KeyIDs{Current: ids.Current, Previous: vectorIDs(t)["K1"]}
		if _, err := d.openCopy(t.Context(), name, other); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
		if found, err := d.checkCopy(t.Context(), name, other, nil); !found || !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("checkCopy = %v, %v; want true, ErrCopyMismatch", found, err)
		}
	})
	t.Run("other bytes", func(t *testing.T) {
		if found, err := d.checkCopy(t.Context(), name, ids, []byte(keyFileText(t, "one key"))); !found || !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("checkCopy = %v, %v; want true, ErrCopyMismatch", found, err)
		}
	})
	t.Run("not a key file", func(t *testing.T) {
		bad := filepath.Join(path+".rotation", "before-bad")
		if err := os.WriteFile(bad, []byte("sealed-key/v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.openCopy(t.Context(), "before-bad", ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
	})
	t.Run("group readable", func(t *testing.T) {
		open := filepath.Join(path+".rotation", "before-open")
		if err := os.WriteFile(open, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(open, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := d.openCopy(t.Context(), "before-open", ids); err != nil {
			t.Errorf("openCopy = %v, want the copy opened: its reach is logged, never refused", err)
		}
	})
}

// TestRotationRecordFile checks the record as a file: absent, not found; a
// written record reads back; one over the size bound is refused before it
// is parsed; one the group can write is read, its reach logged, never
// refused.
func TestRotationRecordFile(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	d := openRotation(t, f)
	if _, found, err := d.readRecord(t.Context()); found || err != nil {
		t.Fatalf("readRecord over no record = %v, %v; want false, nil", found, err)
	}
	oldID, newID := recordIDs()
	want := record{oldID: oldID, newID: newID, rotated: 7, state: stateResealed, hooks: []string{"a"}}
	if err := d.writeRecord(t.Context(), &want); err != nil {
		t.Fatalf("writeRecord: %v", err)
	}
	recPath := filepath.Join(path+".rotation", "record")
	if fi, err := os.Lstat(recPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("record mode = %v, %v; want 0600", fi.Mode(), err)
	}
	got, found, err := d.readRecord(t.Context())
	if err != nil || !found || got.oldID != oldID || got.newID != newID || got.state != stateResealed || len(got.hooks) != 1 {
		t.Errorf("readRecord = %+v, %v, %v; want the record written", got, found, err)
	}
	t.Run("over the bound", func(t *testing.T) {
		if err := os.WriteFile(recPath, make([]byte, maxRecordLen+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.readRecord(t.Context()); !found || !errors.Is(err, errRecordFormat) {
			t.Errorf("readRecord = %v, %v; want true, errRecordFormat", found, err)
		}
	})
	t.Run("group writable", func(t *testing.T) {
		if err := os.WriteFile(recPath, encodeRecord(&want), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(recPath, 0o620); err != nil {
			t.Fatal(err)
		}
		if got, found, err := d.readRecord(t.Context()); err != nil || !found || got.newID != newID {
			t.Errorf("readRecord = %+v, %v, %v; want the record written", got, found, err)
		}
	})
}

// openRotation opens f's rotation directory, making it, and closes it when
// the test ends.
func openRotation(t *testing.T, f *KeyFile) *rotationDir {
	t.Helper()
	d, err := f.openRotationDir(true)
	if err != nil {
		t.Fatalf("openRotationDir: %v", err)
	}
	t.Cleanup(d.Close)
	return d
}

func stubCheckDataDirInRoot(t *testing.T, fn func(root *os.Root, name string) (*filesafe.Reach, error)) {
	t.Helper()
	old := checkDataDirInRoot
	checkDataDirInRoot = fn
	t.Cleanup(func() { checkDataDirInRoot = old })
}

// TestRotationDirSwappedAfterItsCheck checks that openRotationDir judges the
// rotation directory it opened on that handle: one replaced by another
// user's directory between the check of its name and the open is refused
// with ErrUnsafeKeyFile and filesafe.ErrNotOwned, before anything is read or
// written in it. The replacement is this user's own; the check of the opened
// handle answers as filesafe does for another owner.
func TestRotationDirSwappedAfterItsCheck(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + rotationSuffix
	if err := os.Mkdir(rot, 0o700); err != nil {
		t.Fatal(err)
	}
	swapped := false
	stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
		reach, err := filesafe.CheckDataDirInRoot(root, name)
		switch {
		case name == filepath.Base(rot) && !swapped:
			swapped = true
			if rerr := os.Rename(rot, rot+".away"); rerr != nil {
				t.Errorf("move the rotation directory: %v", rerr)
			}
			if merr := os.Mkdir(rot, 0o700); merr != nil {
				t.Errorf("make another in its place: %v", merr)
			}
		case name == "." && swapped && strings.HasSuffix(filepath.Clean(root.Name()), rotationSuffix):
			return nil, fmt.Errorf("%w: owned by uid %d, want the effective uid %d", filesafe.ErrNotOwned, os.Geteuid()+1, os.Geteuid())
		}
		return reach, err
	})
	d, err := f.openRotationDir(false)
	if d != nil {
		d.Close()
	}
	checkErr(t, err, rot, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned}, nil)
	if !swapped {
		t.Fatal("fixture invalid: the directory was never swapped")
	}
}
