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
	if name, ok := FailedName(err); !ok || name != "/srv/dest" {
		t.Errorf("FailedName(enforceMode(closed)) = (%q, %v), want (/srv/dest, true)", name, ok)
	}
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
	t.Run("WriteFile", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "key")
		h := &captureHandler{}
		_, err := WriteFile(t.Context(), path, []byte("new"), WithMode(0o644), WithLogger(slog.New(h)))
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseRename || !errors.Is(err, syscall.EIO) {
			t.Fatalf("WriteFile = %v, want a *WriteError at PhaseRename matching EIO", err)
		}
		assertContent(t, path, "new")
		assertNoPathCause(t, "WriteFile (rename answered EIO after it took effect)", err)
		assertOnlyReachWarn(t, h, warnPrivateFile, ref.Reach)
	})
	t.Run("PendingFile.Commit", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "key")
		h := &captureHandler{}
		pf, err := NewPendingFile(t.Context(), path, WithMode(0o644), WithLogger(slog.New(h)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pf.WriteString("new"); err != nil {
			t.Fatal(err)
		}
		// A platform that cannot show the staging reach warns it at once
		// (macOS); the commit then adds one warning for the final reach.
		staged := len(h.Records())
		_, err = pf.Commit(t.Context())
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseRename || !errors.Is(err, syscall.EIO) {
			t.Fatalf("Commit = %v, want a *WriteError at PhaseRename matching EIO", err)
		}
		assertContent(t, path, "new")
		assertNoPathCause(t, "Commit (rename answered EIO after it took effect)", err)
		added := &captureHandler{}
		for _, r := range h.Records()[staged:] {
			_ = added.Handle(t.Context(), r)
		}
		assertOnlyReachWarn(t, added, warnPrivateFile, ref.Reach)
		before := len(h.Records())
		if _, again := pf.Commit(t.Context()); !errors.Is(again, syscall.EIO) || len(h.Records()) != before {
			t.Errorf("a second Commit = %v with %d new records, want the cached error and none", again, len(h.Records())-before)
		}
	})
}

// WithOwner reads the group back too, and one the filesystem did not store
// is refused.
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
	// A level the chain cannot create names a prefix this package split
	// from the caller's name.
	root, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	_, err = WriteFileInRoot(t.Context(), root, filepath.Join(filepath.Base(dir), "a", "state.json"), []byte("x"), WithMkdirAll(true))
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("WriteFileInRoot(under an unwritable level) = %v, want fs.ErrPermission", err)
	}
	assertNoPathCause(t, "WriteFileInRoot(under an unwritable level)", err)
}

// A refused mkdir level is named as its family names it: relative to the
// caller's root inside one, a prefix of the caller's path for an absolute
// write. Serial: enforceMode is package state.
func TestMkdirMode_ARefusedLevelIsNamedAsTheCallerSpeaks(t *testing.T) {
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(_ *os.File, want os.FileMode, name string) (os.FileMode, error) {
		return want | 0o070, &ModeNotStoredError{name: new(name), Requested: want, Stored: want | 0o070}
	}
	root, dir := openTestRoot(t)
	_, err := WriteFileInRoot(t.Context(), root, "a/f.txt", []byte("x"), WithMkdirMode(0o750))
	if mn, ok := errors.AsType[*ModeNotStoredError](err); !ok || mn.Name() != "a" {
		t.Errorf("WriteFileInRoot(a/f.txt) = %v, want a *ModeNotStoredError naming a", err)
	}
	_, err = WriteFile(t.Context(), filepath.Join(dir, "b", "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if mn, ok := errors.AsType[*ModeNotStoredError](err); !ok || mn.Name() != filepath.Join(dir, "b") {
		t.Errorf("WriteFile(b/f.txt) = %v, want a *ModeNotStoredError naming %s", err, filepath.Join(dir, "b"))
	}
}

// The walk's entries answer Info with a failure named by the entry, its cause
// reduced, though the lstat behind it joins the directory's path, and the
// walk hands its callback those entries.
func TestWalkDirInRoot_AnEntrysInfoReachesNoPath(t *testing.T) {
	t.Parallel()
	_, err := walkEntry{DirEntry: infoFails{}, rel: "sub/gone"}.Info()
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("walkEntry.Info = %v, want fs.ErrNotExist", err)
	}
	if name, ok := FailedName(err); !ok || name != "sub/gone" {
		t.Errorf("FailedName = (%q, %v), want (sub/gone, true)", name, ok)
	}
	assertNoPathCause(t, "walkEntry.Info", err)
	// Through the callback: the walk's batch hands an entry whose lstat fails
	// to a callback that calls Info and returns what it answers.
	root, _ := openTestRoot(t)
	called := false
	w := &rootWalk{ctx: t.Context(), root: root, fn: func(rel string, d fs.DirEntry, walkErr error) error {
		called = true
		if walkErr != nil {
			return walkErr
		}
		_, infoErr := d.Info()
		return infoErr
	}}
	_, _, err = w.visitBatch("sub", []fs.DirEntry{infoFails{}})
	if !called || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("visitBatch = %v (callback ran %v), want the entry's fs.ErrNotExist from the callback", err, called)
	}
	if name, ok := FailedName(err); !ok || name != "sub/gone" {
		t.Errorf("FailedName = (%q, %v), want (sub/gone, true)", name, ok)
	}
	assertNoPathCause(t, "a walk callback returning Info's failure", err)
}

// infoFails is a directory entry named gone whose Info fails as a vanished
// entry's lstat does, naming the joined path.
type infoFails struct{ fs.DirEntry }

func (infoFails) Name() string { return "gone" }

func (infoFails) IsDir() bool { return false }

func (infoFails) Info() (fs.FileInfo, error) {
	return nil, &fs.PathError{Op: "lstat", Path: "/srv/tok3n-abc123/sub/gone", Err: syscall.ENOENT}
}

// A folder this call created that another uid owns by the check is left
// where it is: ErrRaced says the name may no longer hold the call's own
// folder, so the rollback does not remove it. Root only (it chowns the
// created folder). Serial: privateDirCreatedHook is package state.
func TestEnsurePrivateDir_ARacedCreatedFolderIsLeft(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chowning the created folder needs root")
	}
	forms := []struct {
		name string
		call func(base string) error
	}{
		{"EnsurePrivateDir", func(base string) error {
			_, err := EnsurePrivateDir(filepath.Join(base, "keys"))
			return err
		}},
		{"EnsurePrivateDirInRoot", func(base string) error {
			root, err := os.OpenRoot(base)
			if err != nil {
				return err
			}
			defer root.Close()
			_, err = EnsurePrivateDirInRoot(root, "keys")
			return err
		}},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			base := t.TempDir()
			if err := os.Chown(base, 0, 0); err != nil {
				t.Fatal(err)
			}
			probe := filepath.Join(base, "chown-probe")
			if err := os.Mkdir(probe, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(probe, 4242, 4242); err != nil {
				t.Skipf("this root cannot give uid 4242 a directory: %v", err)
			}
			dir := filepath.Join(base, "keys")
			orig := privateDirCreatedHook
			t.Cleanup(func() { privateDirCreatedHook = orig })
			privateDirCreatedHook = func(string) {
				if err := os.Chown(dir, 4242, 4242); err != nil {
					t.Errorf("chown the created folder: %v", err)
				}
			}
			if err := form.call(base); !errors.Is(err, ErrRaced) || !errors.Is(err, ErrNotOwned) {
				t.Fatalf("%s(created folder chowned away) = %v, want ErrRaced and ErrNotOwned", form.name, err)
			}
			if _, statErr := os.Lstat(dir); statErr != nil {
				t.Errorf("Lstat(the raced folder) = %v, want it left in place", statErr)
			}
		})
	}
}
