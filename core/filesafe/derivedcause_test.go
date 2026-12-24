package filesafe

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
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
		"WriteFileInRoot's parent chain through a file": {want: syscall.ENOTDIR, call: func(t *testing.T, root *os.Root, dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := WriteFileInRoot(t.Context(), root, "file/a/state.json", []byte("x"), WithMkdirAll(true))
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
			if tc.want == nil {
				if _, ok := errors.AsType[syscall.Errno](err); !ok {
					t.Errorf("%s = %v, want an errno kept", name, err)
				}
			} else if !errors.Is(err, tc.want) {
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
	const noReason = "filesafe: write temp file: no operating system reason"
	caller := &NameError{Class: errors.New("tok3n-abc123"), Detail: "tok3n-abc123"}
	if got := tempErr(PhaseTempWrite, "d", caller).Error(); got != noReason {
		t.Errorf("Error() of a caller-built *NameError cause = %q, want %q", got, noReason)
	}
	// An earlier write's error a reader hands back, its cause holding no errno.
	nested := &WriteError{Phase: PhaseRename, name: new("d"), cause: holdCause(errors.New(secretPath))}
	outer := &WriteError{Phase: PhaseTempWrite, name: new("d"), cause: holdCause(nested)}
	if got := outer.Error(); got != noReason {
		t.Errorf("Error() of a nested *WriteError cause = %q, want %q", got, noReason)
	}
	assertRendersNoPath(t, err)
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("errors.Is(err, ErrNotOwned) = false, want true")
	}
}

// PendingFile.ReadFrom reduces the staged temp's failure where it arises, so
// a WriterTo reader that wraps it carries no temp path out, while a reader's
// own error keeps its path error.
func TestPendingFileReadFrom_ReducesOnlyTheTempsFailure(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) *PendingFile {
		t.Helper()
		p, err := NewPendingFile(t.Context(), filepath.Join(t.TempDir(), "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Cleanup() })
		return p
	}
	t.Run("a WriterTo wrapping the temp's failure", func(t *testing.T) {
		t.Parallel()
		p := open(t)
		_ = p.File.Close()
		_, err := p.ReadFrom(wrappingWriterTo{})
		if !errors.Is(err, fs.ErrClosed) {
			t.Fatalf("ReadFrom = %v, want fs.ErrClosed", err)
		}
		assertNoPathCause(t, "ReadFrom(a WriterTo wrapping the temp's failure)", err)
	})
	for order, join := range map[string]func(own, write error) error{
		"the reader's error first": func(own, write error) error { return errors.Join(own, write) },
		"the temp's failure first": func(own, write error) error { return errors.Join(write, own) },
	} {
		t.Run("a WriterTo joining, "+order, func(t *testing.T) {
			t.Parallel()
			p := open(t)
			_ = p.File.Close()
			const src = "/srv/caller/source.json"
			own := &fs.PathError{Op: "read", Path: src, Err: syscall.EIO}
			_, err := p.ReadFrom(joiningWriterTo{own: own, join: join})
			if !errors.Is(err, fs.ErrClosed) || !errors.Is(err, own) {
				t.Fatalf("ReadFrom = %v, want the temp's fs.ErrClosed and the reader's own error", err)
			}
			assertOnlyPath(t, "ReadFrom(a WriterTo joining, "+order+")", err, src)
		})
	}
	t.Run("the reader's own error", func(t *testing.T) {
		t.Parallel()
		p := open(t)
		const src = "/srv/caller/source.json"
		_, err := p.ReadFrom(failingReader{&fs.PathError{Op: "read", Path: src, Err: syscall.EIO}})
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != src {
			t.Errorf("ReadFrom = %v, want the reader's own *fs.PathError naming %s", err, src)
		}
		assertOnlyPath(t, "ReadFrom(a failing reader)", err, src)
	})
}

// wrappingWriterTo writes one byte through WriteTo and wraps what the write
// answered, as a decorating source may.
type wrappingWriterTo struct{}

func (wrappingWriterTo) Read([]byte) (int, error) { return 0, io.EOF }

func (wrappingWriterTo) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write([]byte("x"))
	if err != nil {
		return int64(n), fmt.Errorf("the source's copy: %w", err)
	}
	return int64(n), nil
}

// joiningWriterTo writes one byte through WriteTo and joins its own error
// with what the write answered, in join's order.
type joiningWriterTo struct {
	own  error
	join func(own, write error) error
}

func (joiningWriterTo) Read([]byte) (int, error) { return 0, io.EOF }

func (r joiningWriterTo) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write([]byte("x"))
	return int64(n), r.join(r.own, err)
}

// failingReader fails every Read with err.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// A WithMode staging temp another uid owns, as a mount that maps its
// creator to a shared uid leaves it, is refused before anything is changed
// on it. The O_PATH descriptor allows the fstat and nothing else.
func TestEnforcePrivateTemp_RefusesAnotherOwnersTemp(t *testing.T) {
	t.Parallel()
	path, owner := "/proc/version", int64(0)
	if os.Geteuid() == 0 {
		path, owner = filepath.Join(t.TempDir(), "theirs"), 4242
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, int(owner), int(owner)); err != nil {
			t.Skipf("chown: %v", err)
		}
	}
	f, err := os.OpenFile(path, oPath, 0)
	if err != nil {
		t.Skipf("O_PATH open of %s: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	_, err = enforcePrivateTemp(f, "key")
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok || no.Owner != owner || no.ExpectedUID != uidOf(os.Geteuid()) || no.Name() != "key" {
		t.Errorf("enforcePrivateTemp(owned by %d) = %v, want a *NotOwnedError of key expecting the euid", owner, err)
	}
}

// A found leaf whose readable open is refused is judged against the
// uid WithOwner asked for, so a folder the effective uid owns, where another
// was asked, is ErrNotOwned beside the permission error.
// Serial: openatLeaf is package state.
func TestEnsurePrivateDirInRoot_ADeniedFoundLeafIsJudgedAgainstWithOwner(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "d"), 0o700)
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "d" && flags&oPath == 0 && flags&syscall.O_DIRECTORY != 0 {
			return -1, syscall.EACCES
		}
		return orig(dirfd, path, flags, mode)
	}
	euid := os.Geteuid()
	_, err := EnsurePrivateDirInRoot(root, "d", WithOwner(DirOwner{UID: euid + 1, GID: os.Getegid()}))
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("EnsurePrivateDirInRoot(denied open) = %v, want fs.ErrPermission", err)
	}
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok || no.Owner != uidOf(euid) || no.ExpectedUID != uidOf(euid+1) {
		t.Errorf("EnsurePrivateDirInRoot(denied open) = %v, want a *NotOwnedError of owner %d expecting %d", err, euid, euid+1)
	}
}

// A lease inside a root on a nested name opens the lock file by its base
// name on the parent's descriptor, a spelling this package derived, so a
// refusal there reaches no path error.
func TestTryLeaseInRoot_ANestedRefusalReachesNoPath(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(dir, "sub", "app.lock")); err != nil {
		t.Fatal(err)
	}
	l, err := TryLeaseInRoot(root, "sub/app.lock")
	if err == nil {
		_ = l.Close()
		t.Fatal("TryLeaseInRoot(a link at the name) = a lease, want ErrSymlinkTarget")
	}
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("TryLeaseInRoot(a link at the name) = %v, want ErrSymlinkTarget", err)
	}
	if name, ok := FailedName(err); !ok || name != "sub/app.lock" {
		t.Errorf("FailedName = (%q, %v), want (sub/app.lock, true)", name, ok)
	}
	assertNoPathCause(t, "TryLeaseInRoot(a link at the name)", err)
}

// A leaf this call created whose readable open is refused, and which another
// uid owns by then, is no longer the one it made: ErrRaced beside
// ErrNotOwned and the permission error. Root only (it chowns the created leaf).
// Serial: openatLeaf and privateDirCreatedHook are package state.
func TestEnsurePrivateDirInRoot_ADeniedCreatedLeafOfAnotherOwnerIsRaced(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chowning the created leaf needs root")
	}
	root, dir := openPrivateTestRoot(t)
	probe := filepath.Join(dir, "chown-probe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(probe, 4242, 4242); err != nil {
		t.Skipf("this root cannot give uid 4242 a directory: %v", err)
	}
	origHook, origOpen := privateDirCreatedHook, openatLeaf
	t.Cleanup(func() { privateDirCreatedHook, openatLeaf = origHook, origOpen })
	privateDirCreatedHook = func(string) {
		if err := os.Chown(filepath.Join(dir, "d"), 4242, 4242); err != nil {
			t.Errorf("chown the created leaf: %v", err)
		}
	}
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "d" && flags&oPath == 0 && flags&syscall.O_DIRECTORY != 0 {
			return -1, syscall.EACCES
		}
		return origOpen(dirfd, path, flags, mode)
	}
	_, err := EnsurePrivateDirInRoot(root, "d")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, ErrNotOwned) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("EnsurePrivateDirInRoot(created leaf chowned away, open denied) = %v, want ErrRaced, ErrNotOwned and fs.ErrPermission", err)
	}
	if no, ok := errors.AsType[*NotOwnedError](err); !ok || no.Owner != 4242 || no.ExpectedUID != 0 {
		t.Errorf("EnsurePrivateDirInRoot(created leaf chowned away) = %v, want a *NotOwnedError of owner 4242 expecting 0", err)
	}
}

// A read that fails after the open and the stat keeps its errno and reaches
// no path: the descriptor's name is this package's join of root.Name() and
// name. Reading /proc/self/mem at offset 0, which no mapping covers, answers
// EIO.
func TestReadBoundedInRoot_AFailedReadReachesNoPath(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot("/proc/self")
	if err != nil {
		t.Skipf("open /proc/self: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	f, err := os.Open("/proc/self/mem")
	if err != nil {
		t.Skipf("open /proc/self/mem: %v", err)
	}
	_ = f.Close()
	_, err = ReadBoundedInRoot(t.Context(), root, "mem", 1)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("ReadBoundedInRoot(/proc/self, mem) = %v, want EIO", err)
	}
	assertNoPathCause(t, "ReadBoundedInRoot(/proc/self, mem)", err)
}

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
		stubSyncFailure(t)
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
