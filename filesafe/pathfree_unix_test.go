//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A credential-shaped name the operating system refuses for its mode is
// refused through the same typed surface a missing one is: the message holds
// the operation and the reason, and the name comes back from FailedName.
// Root bypasses the modes these fixtures set, so the legs skip there.
func TestPermissionDenied_NamesNoPath(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the directory modes these fixtures set")
	}
	t.Run("SyncDir", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		closed := filepath.Join(dir, "tok3n-abc123")
		if err := os.Mkdir(closed, 0o700); err != nil {
			t.Fatal(err)
		}
		inner := filepath.Join(closed, "state.json")
		if err := os.Mkdir(inner, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(closed, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		_, err := SyncDir(inner)
		if err == nil {
			t.Fatal("SyncDir(under an unsearchable directory) = nil, want an error")
		}
		if want := "filesafe: sync the directory: permission denied"; err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
		assertPathFree(t, "SyncDir(unsearchable)", err.Error())
		if name, ok := FailedName(err); !ok || name != inner {
			t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, inner)
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("errors.Is(err, fs.ErrPermission) = false, want true")
		}
	})
	t.Run("SyncDirInRoot", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		closed := filepath.Join(dir, "tok3n-abc123")
		if err := os.Mkdir(closed, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(closed, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if err := os.Chmod(closed, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		name := filepath.Join("tok3n-abc123", "state.json")
		if _, err := SyncDirInRoot(root, name); err == nil {
			t.Fatal("SyncDirInRoot(under an unsearchable directory) = nil, want an error")
		} else {
			if want := "filesafe: sync the directory: permission denied"; err.Error() != want {
				t.Errorf("message = %q, want %q", err.Error(), want)
			}
			assertPathFree(t, "SyncDirInRoot(unsearchable)", err.Error())
			if got, ok := FailedName(err); !ok || got != name {
				t.Errorf("FailedName() = (%q, %v), want (%q, true)", got, ok, name)
			}
			if !errors.Is(err, fs.ErrPermission) {
				t.Errorf("errors.Is(err, fs.ErrPermission) = false, want true")
			}
		}
	})
	t.Run("WriteFile_WithMkdirAll", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		closed := filepath.Join(dir, "tok3n-abc123")
		if err := os.Mkdir(closed, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		parent := filepath.Join(closed, "sub")
		_, err := WriteFile(t.Context(), filepath.Join(parent, "state.json"), []byte("x"), WithMkdirAll(true))
		if err == nil {
			t.Fatal("WriteFile(WithMkdirAll, into an unwritable directory) = nil, want an error")
		}
		if want := "filesafe: create parent directory: permission denied"; err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
		assertPathFree(t, "WriteFile(WithMkdirAll, unwritable)", err.Error())
		if name, ok := FailedName(err); !ok || name != parent {
			t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, parent)
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("errors.Is(err, fs.ErrPermission) = false, want true")
		}
	})
}

// takeLeaseOrSkip takes an exclusive lease on a fresh lock file inside a
// credential-shaped directory, skipping where this platform has no leases.
func takeLeaseOrSkip(t *testing.T) (*Lease, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	l, err := TryLease(path)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skipf("leases unsupported here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return l, path
}

// The later operations on a Lease name the lock file the caller gave, never
// in the message.
func TestPathFree_LeaseLaterOperations(t *testing.T) {
	t.Parallel()
	t.Run("Close_twice", func(t *testing.T) {
		t.Parallel()
		l, path := takeLeaseOrSkip(t)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		err := l.Close()
		assertNamedCause(t, "Lease.Close twice", err, path, fs.ErrClosed)
		assertNoPathCause(t, "Lease.Close twice", err)
	})
	t.Run("Covers_after_Close", func(t *testing.T) {
		t.Parallel()
		l, path := takeLeaseOrSkip(t)
		_ = l.Close()
		_, err := l.Covers()
		assertNamedCause(t, "Lease.Covers after Close", err, path, fs.ErrClosed)
	})
	t.Run("Covers_through_a_closed_root", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		if err := os.Mkdir(filepath.Join(base, "tok3n-abc123"), 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join("tok3n-abc123", "state.json")
		l, err := TryLeaseInRoot(root, name)
		if errors.Is(err, errors.ErrUnsupported) {
			_ = root.Close()
			t.Skipf("in-root leases unsupported here: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		_ = root.Close()
		_, err = l.Covers()
		assertNamedCause(t, "Lease.Covers through a closed root", err, name, fs.ErrClosed)
	})
}

// EnforceMode names the file it was handed by its own name.
func TestPathFree_EnforceModeClosedFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_, err = EnforceMode(f, 0o600)
	assertNamedCause(t, "EnforceMode(closed)", err, path, fs.ErrClosed)
}

// The legs below need a directory mode the operating system enforces, which
// root bypasses, so they skip there.
func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the directory modes these fixtures set")
	}
}

// A Cleanup whose removal the directory refuses names the destination, keeps
// the retry state, and a retry after the directory reopens succeeds; Close is
// the same call.
func TestPathFree_PendingFileCleanupRefused(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	for name, abort := range map[string]func(*PendingFile) error{
		"Cleanup": (*PendingFile).Cleanup,
		"Close":   (*PendingFile).Close,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			sub := filepath.Join(base, "tok3n-abc123")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			rel := filepath.Join("tok3n-abc123", "state.json")
			p, err := NewPendingFileInRoot(t.Context(), root, rel)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(sub, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
			dest := filepath.Join(base, rel)
			assertNamedCause(t, "PendingFile."+name+" (refused)", abort(p), dest, fs.ErrPermission)
			assertNamedCause(t, "PendingFile."+name+" (retried, refused)", abort(p), dest, fs.ErrPermission)
			if err := os.Chmod(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := abort(p); err != nil {
				t.Errorf("PendingFile.%s after the directory reopened = %v, want nil", name, err)
			}
			if _, err := p.Commit(t.Context()); !errors.Is(err, ErrAborted) {
				t.Errorf("Commit after a finished %s = %v, want ErrAborted", name, err)
			}
		})
	}
}

// A walk that cannot open a directory hands the callback a named error, so
// a callback returning it unchanged carries no path out of WalkDirInRoot,
// neither in its text nor through errors.As.
func TestPathFree_WalkDirInRootUnopenableChild(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	base := t.TempDir()
	child := filepath.Join(base, "tok3n-abc123")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(child, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(child, 0o700) })
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	var seen error
	err = WalkDirInRoot(t.Context(), root, func(_ string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			seen = walkErr
		}
		return walkErr
	})
	assertNamedCause(t, "the walk callback's error", seen, "tok3n-abc123", fs.ErrPermission)
	assertNamedCause(t, "WalkDirInRoot", err, "tok3n-abc123", fs.ErrPermission)
	// The child is a name the walk found, so its cause is reduced.
	assertNoPathCause(t, "WalkDirInRoot", err)
}

// A sweep whose own directory cannot be read returns a named error from both
// forms, the ambient one with the *fs.PathError on the caller's directory.
func TestPathFree_CleanupUnreadableRoot(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	setup := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		return dir
	}
	t.Run("CleanupStaleTempsInRoot", func(t *testing.T) {
		t.Parallel()
		dir := setup(t)
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if err := os.Chmod(dir, 0o300); err != nil {
			t.Fatal(err)
		}
		_, err = CleanupStaleTempsInRoot(t.Context(), root, time.Hour)
		assertNamedCause(t, "CleanupStaleTempsInRoot(unreadable)", err, ".", fs.ErrPermission)
	})
	for name, opts := range map[string][]SweepOption{
		"CleanupStaleTemps":           nil,
		"CleanupStaleTemps_recursive": {WithRecursive(true)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := setup(t)
			if err := os.Chmod(dir, 0o300); err != nil {
				t.Fatal(err)
			}
			_, err := CleanupStaleTemps(t.Context(), dir, time.Hour, opts...)
			assertNamedCause(t, name+"(unreadable)", err, dir, fs.ErrPermission)
			if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != dir {
				t.Errorf("%s(unreadable) = %v, want a *fs.PathError naming %s", name, err, dir)
			}
		})
	}
}

// CleanupStaleTemps' late exit, a failure of the directory after it opened,
// names the caller's own directory rather than the rooted sweep's ".", and
// holds no path. A closed root is the failure here, since a mode refusal
// stops the open before the sweep runs.
func TestPathFree_CleanupLateExitNamesTheCallersDirectory(t *testing.T) {
	t.Parallel()
	for _, recursive := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dirOpenName(dir))
		if err != nil {
			t.Fatal(err)
		}
		_ = root.Close()
		_, err = CleanupStaleTempsInRoot(t.Context(), root, time.Hour, WithRecursive(recursive))
		err = sweepDirErr(dir, err)
		if name, ok := FailedName(err); !ok || name != dir {
			t.Errorf("recursive %t: FailedName = (%q, %v), want (%q, true)", recursive, name, ok, dir)
		}
		assertNoPathCause(t, "the sweep's late exit", err)
		assertNamedCause(t, "the sweep's late exit", err, dir, fs.ErrClosed)
	}
}

// The same late exit through CleanupStaleTemps itself: the directory loses
// its modes after the sweep opened it, so the walk's first look at "." is
// refused, and the error names the caller's directory, not ".", with no path.
func TestPathFree_CleanupStaleTempsLateExitNamesTheCallersDirectory(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	for _, recursive := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "tok3n-abc123")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		ctx := &redirectCtx{Context: t.Context(), act: func() {
			if err := os.Chmod(dir, 0); err != nil {
				t.Error(err)
			}
		}}
		_, err := CleanupStaleTemps(ctx, dir, time.Hour, WithRecursive(recursive))
		assertNamedCause(t, "CleanupStaleTemps' late exit", err, dir, fs.ErrPermission)
		assertNoPathCause(t, "CleanupStaleTemps' late exit", err)
	}
}

// A descriptor that is already closed reaches fs.ErrClosed here, because the
// unix File.Stat refuses on the standard library's own validity check.
// Windows surfaces the operating system's invalid-handle error instead, so
// pathfree_test.go asserts only the name and the path-free message.
func TestPathFree_ReadBoundedFileClosedFileIsClosed(t *testing.T) {
	t.Parallel()
	_, err := readBoundedClosedFile(t)
	if !errors.Is(err, fs.ErrClosed) {
		t.Errorf("ReadBoundedFile(closed) = %v, want it to match %v", err, fs.ErrClosed)
	}
}
