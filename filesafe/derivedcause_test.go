package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Each public call below fails on a name this package derived from its
// arguments (a temp, a probe file, a parent, a path component, a walk's root),
// so no *fs.PathError or *os.LinkError in the error's tree may name it, while
// errors.Is still matches the errno (security.md). A failure on the name the
// caller passed may keep the path error naming that name alone.
func TestDerivedCauses_ReachNoPath(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*os.Root, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		return root, dir
	}
	type derivedCase struct {
		call func(*testing.T, *os.Root, string) error
		want error
	}
	notExist := func(call func(*testing.T, *os.Root, string) error) derivedCase {
		return derivedCase{call, fs.ErrNotExist}
	}
	for name, tc := range map[string]derivedCase{
		"WriteFileInRoot's temp open in a missing directory": notExist(func(t *testing.T, root *os.Root, _ string) error {
			_, err := WriteFileInRoot(t.Context(), root, "missing/state.json", []byte("x"))
			return err
		}),
		"NewPendingFileInRoot's temp open in a missing directory": notExist(func(t *testing.T, root *os.Root, _ string) error {
			_, err := NewPendingFileInRoot(t.Context(), root, "missing/state.json")
			return err
		}),
		"ProbeWritableInRoot's probe open in a missing directory": notExist(func(t *testing.T, root *os.Root, _ string) error {
			res, err := ProbeWritableInRoot(t.Context(), root, "missing")
			if err != nil {
				return err
			}
			return res.Err
		}),
		"RemoveFileInRoot's leaf under a directory": notExist(func(t *testing.T, root *os.Root, dir string) error {
			if err := os.Mkdir(filepath.Join(dir, "a"), 0o700); err != nil {
				t.Fatal(err)
			}
			return RemoveFileInRoot(root, "a/missing")
		}),
		"OpenParentInRoot's missing component": notExist(func(_ *testing.T, root *os.Root, _ string) error {
			p, _, err := OpenParentInRoot(root, "missing/state.json")
			if err == nil {
				_ = p.Close()
			}
			return err
		}),
		"WriteFile's missing parent": notExist(func(t *testing.T, _ *os.Root, dir string) error {
			_, err := WriteFile(t.Context(), filepath.Join(dir, "missing", "state.json"), []byte("x"))
			return err
		}),
		"WriteFile's parent chain through a file": {want: syscall.ENOTDIR, call: func(t *testing.T, _ *os.Root, dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := WriteFile(t.Context(), filepath.Join(dir, "file", "a", "state.json"), []byte("x"), WithMkdirAll(true))
			return err
		}},
		"WalkDirInRoot over a closed root": {want: fs.ErrClosed, call: func(t *testing.T, _ *os.Root, dir string) error {
			closed, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			_ = closed.Close()
			var got error
			_ = WalkDirInRoot(t.Context(), closed, func(_ string, _ fs.DirEntry, err error) error {
				got = err
				return err
			})
			return got
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, dir := open(t)
			err := tc.call(t, root, dir)
			if !errors.Is(err, tc.want) {
				t.Errorf("%s = %v, want it to match %v", name, err, tc.want)
			}
			assertNoPathCause(t, name, err)
		})
	}
}

// A failure on the very name the caller passed keeps the path error naming
// it, so errors.As still reaches what the caller gave, os.Root's own escape
// refusal included, which marotte's spec loader matches.
func TestCallerNameCauses_StayWhole(t *testing.T) {
	t.Parallel()
	t.Run("ProbeWritable on a missing directory", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "missing")
		res, err := ProbeWritable(t.Context(), missing)
		if err != nil {
			t.Fatal(err)
		}
		if pe, ok := errors.AsType[*fs.PathError](res.Err); !ok || pe.Path != missing {
			t.Errorf("ProbeWritable(missing).Err = %v, want a *fs.PathError naming %s", res.Err, missing)
		}
		assertOnlyPath(t, "ProbeWritable(missing)", res.Err, missing)
	})
	t.Run("CleanupStaleTemps on a file", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CleanupStaleTemps(t.Context(), file, time.Hour)
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != file {
			t.Errorf("CleanupStaleTemps(file) = %v, want a *fs.PathError naming %s", err, file)
		}
		assertOnlyPath(t, "CleanupStaleTemps(file)", err, file)
	})
	t.Run("ReadBoundedInRoot through a link out of the root", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		dir := filepath.Join(base, "root")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "outside"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "outside"), filepath.Join(dir, "link")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		_, err = ReadBoundedInRoot(t.Context(), root, "link", 16)
		pe, ok := errors.AsType[*fs.PathError](err)
		if !ok || pe.Path != "link" || !strings.Contains(pe.Err.Error(), "escapes") {
			t.Errorf("ReadBoundedInRoot(link out of the root) = %v, want os.Root's escape *fs.PathError naming link", err)
		}
		assertOnlyPath(t, "ReadBoundedInRoot(link out of the root)", err, "link")
	})
}

// A WriteError whose cause is one of this package's typed refusals, holding
// no errno, renders the fixed text of the sentinel it unwraps to, and a
// *NameError a caller built renders none of its text.
func TestWriteError_RendersAnOwnTypedCause(t *testing.T) {
	t.Parallel()
	no := &NotOwnedError{name: new("/srv/tok3n-abc123/key"), Owner: 4242, EUID: 1000, ExpectedUID: 1000}
	err := tempErr(PhaseTempCreate, "/srv/tok3n-abc123/key", no)
	if want := "filesafe: create temp file: not owned by the expected uid"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	caller := &NameError{Class: errors.New("tok3n-abc123"), Detail: "tok3n-abc123"}
	if want := "filesafe: write temp file: no operating system reason"; tempErr(PhaseTempWrite, "d", caller).Error() != want {
		t.Errorf("Error() of a caller-built *NameError cause = %q, want %q", tempErr(PhaseTempWrite, "d", caller).Error(), want)
	}
	assertRendersNoPath(t, err)
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("errors.Is(err, ErrNotOwned) = false, want true")
	}
}
