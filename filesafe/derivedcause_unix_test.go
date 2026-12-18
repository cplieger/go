//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// assertNamesOnly fails t unless every *NameError in err's tree names name:
// a refusal about a staged temp is named by the destination, never by the
// temp's own path.
func assertNamesOnly(t *testing.T, call string, err error, name string) {
	t.Helper()
	var walk func(error)
	walk = func(e error) {
		if ne, ok := e.(*NameError); ok && ne.Name() != name { //nolint:errorlint // the walk visits every node itself
			t.Errorf("%s = %v: a *NameError in its tree names %q, want %q", call, err, ne.Name(), name)
		}
		switch u := e.(type) {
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
}

// failChmod makes every enforceMode from the nth on fail with the raw error
// fchmod(2) gives, the descriptor's own path in it, so the caller's own
// reduction is what is under test. Serial: package state.
func failChmod(t *testing.T, nth int) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	calls := 0
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		if calls++; calls < nth {
			return orig(f, want, name)
		}
		return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EIO}
	}
}

// enforceMode, on a descriptor this package opened, names its refusal by the
// name it is given and reduces the cause, where EnforceMode, on the caller's
// own file, names that file and keeps the cause whole.
func TestEnforceMode_TheInternalFormNamesTheGivenName(t *testing.T) {
	t.Parallel()
	f, err := os.CreateTemp(t.TempDir(), ".atomicfile-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_, err = enforceMode(f, 0o600, "/srv/dest")
	if !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("enforceMode(closed) = %v, want fs.ErrClosed", err)
	}
	assertNoPathCause(t, "enforceMode(closed)", err)
	assertNamesOnly(t, "enforceMode(closed)", err, "/srv/dest")
	_, err = EnforceMode(f, 0o600)
	if name, ok := FailedName(err); !ok || name != filepath.Clean(f.Name()) {
		t.Errorf("FailedName(EnforceMode(closed)) = (%q, %v), want (%q, true)", name, ok, f.Name())
	}
	assertOnlyPath(t, "EnforceMode(closed)", err, f.Name())
}

// A mode the write or the probe could not set on its staged file is refused
// in the destination's name, with no path error naming the temp.
func TestDerivedCauses_AFailedChmodNamesTheDestination(t *testing.T) {
	t.Run("WithMode staging", func(t *testing.T) {
		failChmod(t, 1)
		dest := filepath.Join(t.TempDir(), "key")
		_, err := WriteFile(t.Context(), dest, []byte("k"), WithMode(0o600))
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseTempCreate || !errors.Is(err, syscall.EIO) {
			t.Fatalf("WriteFile = %v, want a *WriteError at PhaseTempCreate matching EIO", err)
		}
		assertNoPathCause(t, "WriteFile(WithMode, chmod refused)", err)
		assertNamesOnly(t, "WriteFile(WithMode, chmod refused)", err, dest)
	})
	t.Run("WithDataMode final chmod", func(t *testing.T) {
		failChmod(t, 2)
		dest := filepath.Join(t.TempDir(), "data")
		_, err := WriteFile(t.Context(), dest, []byte("d"), WithDataMode(0o640))
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseTempChmod {
			t.Fatalf("WriteFile = %v, want a *WriteError at PhaseTempChmod", err)
		}
		assertNoPathCause(t, "WriteFile(WithDataMode, final chmod refused)", err)
		assertNamesOnly(t, "WriteFile(WithDataMode, final chmod refused)", err, dest)
	})
	t.Run("probe final chmod", func(t *testing.T) {
		failChmod(t, 2)
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir, WithDataMode(0o640))
		if err != nil || res.Phase != ProbePhaseChmod || !errors.Is(res.Err, syscall.EIO) {
			t.Fatalf("ProbeWritable = (%+v, %v), want ProbePhaseChmod matching EIO", res, err)
		}
		assertNoPathCause(t, "ProbeWritable(final chmod refused)", res.Err)
	})
}

// stubSyncFailure makes every directory flush fail as fsync(2) would, naming
// the descriptor's own path. Serial: package state.
func stubSyncFailure(t *testing.T) {
	t.Helper()
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error { return &fs.PathError{Op: "sync", Path: d.Name(), Err: syscall.EIO} }
}

// A flush of a directory this package opened through a root reaches no path
// error, whatever name its descriptor carries.
func TestDerivedCauses_AFailedRootedFlushReachesNoPath(t *testing.T) {
	stubSyncFailure(t)
	root, dir := openTestRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := SyncDirInRoot(root, "sub")
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("SyncDirInRoot = %v, want EIO", err)
	}
	if name, ok := FailedName(err); !ok || name != "sub" {
		t.Errorf("FailedName = (%q, %v), want (sub, true)", name, ok)
	}
	assertNoPathCause(t, "SyncDirInRoot(flush refused)", err)
}

// A private directory whose parent cannot be synced stays, so the call that
// fails warns its reach, and the failure names the parent with its cause
// reduced. Serial: package state.
func TestEnsurePrivateDir_AFailedParentSyncWarnsTheReach(t *testing.T) {
	t.Run("EnsurePrivateDir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "found")
		mkdirExact(t, dir, 0o750)
		want, err := CheckDataDir(dir)
		if err != nil || want == nil {
			t.Fatalf("CheckDataDir(found 0750) = (%v, %v), want a reach", want, err)
		}
		orig := openSyncParent
		t.Cleanup(func() { openSyncParent = orig })
		openSyncParent = func(parent string) (*os.File, error) {
			return nil, &fs.PathError{Op: "open", Path: parent, Err: syscall.EIO}
		}
		h := &captureHandler{}
		_, err = EnsurePrivateDir(dir, WithLogger(slog.New(h)))
		if !errors.Is(err, ErrParentNotSynced) || !errors.Is(err, syscall.EIO) {
			t.Fatalf("EnsurePrivateDir = %v, want ErrParentNotSynced matching EIO", err)
		}
		assertNoPathCause(t, "EnsurePrivateDir(parent sync refused)", err)
		assertOnlyReachWarn(t, h, warnPrivateDir, want)
	})
	t.Run("EnsurePrivateDirInRoot", func(t *testing.T) {
		root, base := openTestRoot(t)
		mkdirExact(t, filepath.Join(base, "found"), 0o750)
		want, err := CheckDataDirInRoot(root, "found")
		if err != nil || want == nil {
			t.Fatalf("CheckDataDirInRoot(found 0750) = (%v, %v), want a reach", want, err)
		}
		stubSyncFailure(t)
		h := &captureHandler{}
		_, err = EnsurePrivateDirInRoot(root, "found", WithLogger(slog.New(h)))
		if !errors.Is(err, ErrParentNotSynced) || !errors.Is(err, syscall.EIO) {
			t.Fatalf("EnsurePrivateDirInRoot = %v, want ErrParentNotSynced matching EIO", err)
		}
		assertNoPathCause(t, "EnsurePrivateDirInRoot(parent sync refused)", err)
		assertOnlyReachWarn(t, h, warnPrivateDir, want)
	})
}

// A rename that took effect but answered an error has published the file,
// so its reach is warned once, as for a write that reports publication, and
// the rename's *os.LinkError, which names the temp, is not reachable.
// Serial: rootRename is package state.
func TestWriteFile_APublishedRenameErrorWarnsTheReach(t *testing.T) {
	skipModeOptions(t)
	ref, err := WriteFile(t.Context(), filepath.Join(t.TempDir(), "ref"), []byte("r"), WithMode(0o644))
	if err != nil || ref.Reach == nil {
		t.Fatalf("WriteFile(ref, WithMode 0644) = (%+v, %v), want a reach", ref, err)
	}
	stubRootRename(t, func(root *os.Root, oldname, newname string) error {
		if err := root.Rename(oldname, newname); err != nil {
			return err
		}
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: syscall.EIO}
	})
	for name, write := range map[string]func(path string, l *slog.Logger) error{
		"WriteFile": func(path string, l *slog.Logger) error {
			_, err := WriteFile(t.Context(), path, []byte("new"), WithMode(0o644), WithLogger(l))
			return err
		},
		"PendingFile.Commit": func(path string, l *slog.Logger) error {
			pf, err := NewPendingFile(t.Context(), path, WithMode(0o644), WithLogger(l))
			if err != nil {
				return err
			}
			if _, err := pf.WriteString("new"); err != nil {
				return err
			}
			_, err = pf.Commit(t.Context())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			h := &captureHandler{}
			err := write(path, slog.New(h))
			if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseRename || !errors.Is(err, syscall.EIO) {
				t.Fatalf("%s = %v, want a *WriteError at PhaseRename matching EIO", name, err)
			}
			assertContent(t, path, "new")
			assertNoPathCause(t, name+" (rename answered EIO after it took effect)", err)
			assertOnlyReachWarn(t, h, warnPrivateFile, ref.Reach)
		})
	}
}

// M13: WithOwner reads the group back too, and one the filesystem did not
// store is refused.
func TestDirOwner_ReadBackRefusesAGroupNotStored(t *testing.T) {
	t.Parallel()
	fi := ownedBy{FileInfo: fixedFileInfo{mode: os.ModeDir | 0o700}, uid: 42}
	err := (&DirOwner{UID: 42, GID: 1}).readBackErr(fi, "d")
	ne, ok := errors.AsType[*NameError](err)
	if !ok || ne.Name() != "d" || ne.Detail != "the group WithOwner set was not stored" {
		t.Errorf("readBackErr(uid 42, gid 0) = %v, want the group-not-stored refusal of d", err)
	}
	if err := (&DirOwner{UID: 42, GID: 0}).readBackErr(fi, "d"); err != nil {
		t.Errorf("readBackErr(uid 42, gid 0 as asked) = %v, want nil", err)
	}
}

// A directory this call created that another uid owns by the time it is
// judged is no longer the one it made: ErrRaced, with ErrNotOwned.
func TestPrivateDirVerdict_ACreatedDirectoryOfAnotherOwnerIsRaced(t *testing.T) {
	t.Parallel()
	path := "/"
	if os.Geteuid() == 0 {
		path = filepath.Join(t.TempDir(), "theirs")
		mkdirExact(t, path, 0o700)
		if err := os.Chown(path, 4242, 4242); err != nil {
			t.Skipf("chown: %v", err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	_, err = privateDirVerdict(f, "d", true, buildPrivateDirCfg(nil))
	if !errors.Is(err, ErrRaced) || !errors.Is(err, ErrNotOwned) {
		t.Errorf("privateDirVerdict(created, owned by another uid) = %v, want ErrRaced and ErrNotOwned", err)
	}
}

// A probe whose staging setup failed and whose unlink was refused reports
// the probe file it left. Serial: package state.
func TestProbeWritable_AStagingFailureReportsTheLeftFile(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	orig := enforceMode
	t.Cleanup(func() {
		enforceMode = orig
		_ = os.Chmod(dir, 0o700)
	})
	enforceMode = func(*os.File, os.FileMode, string) (os.FileMode, error) {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("make the directory refuse the unlink: %v", err)
		}
		return 0, syscall.EIO
	}
	res, err := ProbeWritable(t.Context(), dir, WithDataMode(0o640))
	if err != nil || res.Phase != ProbePhaseCreate || !errors.Is(res.Err, syscall.EIO) {
		t.Fatalf("ProbeWritable = (%+v, %v), want ProbePhaseCreate matching EIO", res, err)
	}
	if !res.Leaked || !IsPackageTemp(res.Name) {
		t.Errorf("ProbeResult = %+v, want Leaked with the probe file's name", res)
	}
	if _, statErr := os.Lstat(filepath.Join(dir, res.Name)); statErr != nil {
		t.Errorf("Lstat(the left probe file) = %v, want it on disk", statErr)
	}
}

// A temp the directory refuses to create is a PhaseTempCreate failure whose
// cause names no path, though the open named the generated temp.
func TestDerivedCauses_AnUnwritableDirectoryNamesNoTemp(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := WriteFile(t.Context(), filepath.Join(dir, "state.json"), []byte("x"))
	if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseTempCreate || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("WriteFile(unwritable dir) = %v, want a *WriteError at PhaseTempCreate matching fs.ErrPermission", err)
	}
	assertNoPathCause(t, "WriteFile(unwritable dir)", err)
	res, err := ProbeWritable(t.Context(), dir)
	if err != nil || res.Phase != ProbePhaseCreate {
		t.Fatalf("ProbeWritable(unwritable dir) = (%+v, %v), want ProbePhaseCreate", res, err)
	}
	assertNoPathCause(t, "ProbeWritable(unwritable dir)", res.Err)
}
