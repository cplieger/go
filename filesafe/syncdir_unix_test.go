//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// A flush of a directory the caller populated itself is the whole point of the
// export: bolttable links a file into a store's directory, so the new name
// needs its parent flushed by a call no write of this package made.
func TestSyncDir_FlushesAndReportsDurable(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "linked"), []byte("x"), 0o600); err != nil {
			t.Fatalf("seed write = %v", err)
		}
		res, err := SyncDir(dir)
		if err != nil {
			t.Fatalf("SyncDir(%q) = %v, want nil error", dir, err)
		}
		if !res.Durable {
			t.Errorf("SyncDir(%q).Durable = false, want true on unix", dir)
		}
		if res.Path != dir {
			t.Errorf("SyncDir(%q).Path = %q, want %q", dir, res.Path, dir)
		}
	})

	t.Run("in root", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		res, err := SyncDirInRoot(root, "sub")
		if err != nil {
			t.Fatalf("SyncDirInRoot(sub) = %v, want nil error", err)
		}
		if !res.Durable {
			t.Errorf("SyncDirInRoot(sub).Durable = false, want true on unix")
		}
		if want := filepath.Join(dir, "sub"); res.Path != want {
			t.Errorf("SyncDirInRoot(sub).Path = %q, want %q", res.Path, want)
		}
	})

	t.Run("in root dot flushes the root itself", func(t *testing.T) {
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		res, err := SyncDirInRoot(root, ".")
		if err != nil {
			t.Fatalf("SyncDirInRoot(.) = %v, want nil error", err)
		}
		if !res.Durable {
			t.Errorf("SyncDirInRoot(.).Durable = false, want true on unix")
		}
	})
}

// A failed flush is the whole of the call, so it is an error, unlike a write's
// directory sync which reports Durable false with a nil error because the data
// still reached its path. Pins the deviation SyncDirResult.Durable documents.
func TestSyncDir_FlushFailureIsAnError(t *testing.T) {
	sentinel := errors.New("injected dir fsync failure")

	t.Run("absolute", func(t *testing.T) {
		stubSyncDirFile(t, sentinel)
		dir := t.TempDir()

		res, err := SyncDir(dir)
		if !errors.Is(err, sentinel) {
			t.Errorf("SyncDir(flush fails) error = %v, want %v", err, sentinel)
		}
		if res.Durable {
			t.Errorf("SyncDir(flush fails).Durable = true, want false")
		}
		if res.Path != "" {
			t.Errorf("SyncDir(flush fails).Path = %q, want empty: a failed call carries no verdict", res.Path)
		}
	})

	t.Run("in root", func(t *testing.T) {
		stubSyncDirFile(t, sentinel)
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		res, err := SyncDirInRoot(root, ".")
		if !errors.Is(err, sentinel) {
			t.Errorf("SyncDirInRoot(flush fails) error = %v, want %v", err, sentinel)
		}
		if res.Durable {
			t.Errorf("SyncDirInRoot(flush fails).Durable = true, want false")
		}
		if res.Path != "" {
			t.Errorf("SyncDirInRoot(flush fails).Path = %q, want empty: a failed call carries no verdict", res.Path)
		}
	})
}

// Durable is a claim about one directory, so the call must flush the directory
// the caller named and no other. The seam reports the directory each flush
// actually ran on.
func TestSyncDir_FlushesTheDirectoryNamed(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		dir := filepath.Join(t.TempDir(), "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		if _, err := SyncDir(dir); err != nil {
			t.Fatalf("SyncDir = %v, want nil error", err)
		}
		assertSyncedDir(t, synced(), dir)
	})

	t.Run("in root", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub", "inner")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		if _, err := SyncDirInRoot(root, "sub/inner"); err != nil {
			t.Fatalf("SyncDirInRoot = %v, want nil error", err)
		}
		assertSyncedDir(t, synced(), dir)
	})

	t.Run("in root dot", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		if _, err := SyncDirInRoot(root, "."); err != nil {
			t.Fatalf("SyncDirInRoot(.) = %v, want nil error", err)
		}
		assertSyncedDir(t, synced(), base)
	})
}

// assertSyncedDir requires exactly one flush, on want.
func assertSyncedDir(t *testing.T, synced []os.FileInfo, want string) {
	t.Helper()
	if len(synced) != 1 {
		t.Fatalf("flushes = %d, want 1", len(synced))
	}
	fi, err := os.Stat(want)
	if err != nil {
		t.Fatalf("Stat(%s) = %v", want, err)
	}
	if !os.SameFile(synced[0], fi) {
		t.Errorf("the flush ran on another directory than %s", want)
	}
}

// A directory sync acknowledges one directory's entries, so a name repointed
// while it is being opened must not flush the directory it now names and
// report the entries of the one the caller asked for as durable. The link at
// the name earns ErrSymlinkTarget and the replacement ErrRaced, one pair for
// both forms, as confirmChildEntry answers for a path component.
func TestSyncDir_NameRepointedWhileOpeningIsRefused(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir, other := filepath.Join(base, "sub"), filepath.Join(base, "other")
		for _, d := range []string{dir, other} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatalf("seed mkdir = %v", err)
			}
		}
		withPinOpenHook(t, once(func() {
			if err := os.Rename(dir, filepath.Join(base, "sub.moved")); err != nil {
				t.Errorf("move the named directory aside: %v", err)
			}
			if err := os.Symlink("other", dir); err != nil {
				t.Errorf("point the name at another directory: %v", err)
			}
		}))

		_, err := SyncDir(dir)
		if !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDir(name repointed while opening) = %v, want ErrSymlinkTarget", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDir(name repointed while opening) = %v, want ErrRaced too", err)
		}
		// Only on Linux is the leaf open the kernel's own no-follow open, so
		// only there is there a failed syscall to keep an errno from.
		if runtime.GOOS == "linux" {
			if _, ok := errors.AsType[syscall.Errno](err); !ok {
				t.Errorf("SyncDir(name repointed while opening) = %v, lost the open's own errno", err)
			}
		}
		if len(synced()) != 0 {
			t.Error("the call flushed a directory although it refused the name")
		}
	})

	t.Run("in root", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir, other := filepath.Join(base, "sub"), filepath.Join(base, "other")
		for _, d := range []string{dir, other} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatalf("seed mkdir = %v", err)
			}
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		withPinOpenHook(t, once(func() {
			if err := os.Rename(dir, filepath.Join(base, "sub.moved")); err != nil {
				t.Errorf("move the named directory aside: %v", err)
			}
			if err := os.Symlink("other", dir); err != nil {
				t.Errorf("point the name at another directory: %v", err)
			}
		}))

		_, err = SyncDirInRoot(root, "sub")
		if !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDirInRoot(name repointed while opening) = %v, want ErrSymlinkTarget", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDirInRoot(name repointed while opening) = %v, want ErrRaced too", err)
		}
		// Only on Linux is the in-root leaf open the kernel's own no-follow
		// open, so only there is there a failed syscall to keep an errno from.
		if runtime.GOOS == "linux" {
			if _, ok := errors.AsType[syscall.Errno](err); !ok {
				t.Errorf("SyncDirInRoot(name repointed while opening) = %v, lost the open's own errno", err)
			}
		}
		if len(synced()) != 0 {
			t.Error("the call flushed a directory although it refused the name")
		}
	})
}

// A non-directory planted onto the name is the planted link's sibling input:
// one event, so both forms answer it alike, with the occupant's own class and
// ErrRaced. A caller that retries on ErrRaced must not read a permanent
// refusal from one form for a race the other reports.
func TestSyncDir_NonDirectoryPlantedWhileOpeningIsRefused(t *testing.T) {
	plant := func(t *testing.T, base, dir string) {
		t.Helper()
		if err := os.Rename(dir, filepath.Join(base, "saved")); err != nil {
			t.Errorf("rename the named directory aside: %v", err)
		}
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Errorf("leave a regular file at the name: %v", err)
		}
	}

	t.Run("absolute", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		withPinOpenHook(t, once(func() { plant(t, base, dir) }))

		_, err := SyncDir(dir)
		if !errors.Is(err, ErrNotDirectory) {
			t.Errorf("SyncDir(a file planted at the name) = %v, want ErrNotDirectory", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDir(a file planted at the name) = %v, want ErrRaced too", err)
		}
		if runtime.GOOS == "linux" {
			if _, ok := errors.AsType[syscall.Errno](err); !ok {
				t.Errorf("SyncDir(a file planted at the name) = %v, lost the open's own errno", err)
			}
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})

	t.Run("in root", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		withPinOpenHook(t, once(func() { plant(t, base, dir) }))

		_, err = SyncDirInRoot(root, "sub")
		if !errors.Is(err, ErrNotDirectory) {
			t.Errorf("SyncDirInRoot(a file planted at the name) = %v, want ErrNotDirectory", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDirInRoot(a file planted at the name) = %v, want ErrRaced too", err)
		}
		// Only on Linux is the in-root leaf open the kernel's own no-follow
		// open, so only there is there a failed syscall to keep an errno from.
		if runtime.GOOS == "linux" {
			if _, ok := errors.AsType[syscall.Errno](err); !ok {
				t.Errorf("SyncDirInRoot(a file planted at the name) = %v, lost the open's own errno", err)
			}
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})
}

// A name taken away in the same window, by a removal or by a link planted and
// then dropped, leaves nothing to class: the pre-check passed, so the refusal
// is still a race, and the kernel's own errno comes with it.
func TestSyncDir_NameGoneWhileOpeningIsRaced(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		withPinOpenHook(t, once(func() {
			if err := os.Rename(dir, filepath.Join(base, "saved")); err != nil {
				t.Errorf("take the name away: %v", err)
			}
		}))

		_, err := SyncDir(dir)
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDir(the name taken away while opening) = %v, want ErrRaced", err)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("SyncDir(the name taken away while opening) = %v, want fs.ErrNotExist too", err)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != dir {
			t.Errorf("SyncDir(the name taken away while opening) = %v, want the open's *fs.PathError naming %s", err, dir)
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})

	t.Run("in root", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		withPinOpenHook(t, once(func() {
			if err := os.Rename(dir, filepath.Join(base, "saved")); err != nil {
				t.Errorf("take the name away: %v", err)
			}
		}))

		_, err = SyncDirInRoot(root, "sub")
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDirInRoot(the name taken away while opening) = %v, want ErrRaced", err)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("SyncDirInRoot(the name taken away while opening) = %v, want fs.ErrNotExist too", err)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != "sub" {
			t.Errorf("SyncDirInRoot(the name taken away while opening) = %v, want the open's *fs.PathError naming sub", err)
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})
}

// syncDirRefusal is the one classifier both forms call after a failed open, so
// its rule is pinned once rather than per form: what the name holds now, set
// against what the check inspected, decides whether the refusal is a race a
// retry cures, and the open's own error stays in the chain whichever answer it
// gives. The cases are every state the name can be in when the open failed.
func TestSyncDirRefusal_ClassesTheNameAfterAFailedOpen(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir, other := filepath.Join(base, "sub"), filepath.Join(base, "other")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
	}
	file, link := filepath.Join(base, "file"), filepath.Join(base, "link")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("seed file = %v", err)
	}
	if err := os.Symlink("sub", link); err != nil {
		t.Fatalf("seed link = %v", err)
	}
	before, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("seed lstat = %v", err)
	}
	holds := func(path string) func(string) (os.FileInfo, error) {
		return func(string) (os.FileInfo, error) { return os.Lstat(path) }
	}
	unreadable := func(errno syscall.Errno) func(string) (os.FileInfo, error) {
		return func(name string) (os.FileInfo, error) {
			return nil, &fs.PathError{Op: "lstat", Path: name, Err: errno}
		}
	}
	openFailed := func(errno syscall.Errno) error {
		return &fs.PathError{Op: "openat", Path: "sub", Err: errno}
	}
	escapeRoot, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	_, escaped := escapeRoot.OpenFile("..", os.O_RDONLY, 0)
	_ = escapeRoot.Close()

	tests := []struct {
		name  string
		lstat func(string) (os.FileInfo, error)
		err   error
		class error
		raced bool
	}{
		{name: "the name is gone", lstat: unreadable(syscall.ENOENT), err: openFailed(syscall.ENOENT), raced: true},
		{name: "a component is no longer a directory", lstat: unreadable(syscall.ENOTDIR), err: openFailed(syscall.ENOTDIR), raced: true},
		{name: "a component became a link loop", lstat: unreadable(syscall.ELOOP), err: openFailed(syscall.ELOOP), raced: true},
		{name: "the name cannot be read right now", lstat: unreadable(syscall.EACCES), err: openFailed(syscall.EACCES)},
		{name: "the filesystem answered an io error", lstat: unreadable(syscall.EIO), err: openFailed(syscall.EIO)},
		{name: "a link was planted at the name", lstat: holds(link), err: openFailed(syscall.ELOOP), class: ErrSymlinkTarget, raced: true},
		{name: "a regular file was planted at the name", lstat: holds(file), err: openFailed(syscall.ENOTDIR), class: ErrNotDirectory, raced: true},
		{name: "another directory holds the name", lstat: holds(other), err: openFailed(syscall.EACCES), raced: true},
		{name: "the occupant is gone again", lstat: holds(dir), err: openFailed(syscall.ELOOP), raced: true},
		{name: "the name was absent at the open and resolves again", lstat: holds(dir), err: openFailed(syscall.ENOENT), raced: true},
		{name: "the directory itself refused the open", lstat: holds(dir), err: openFailed(syscall.EACCES)},
		{name: "os.Root refused a link that is gone again", lstat: holds(dir), err: escaped, raced: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := syncDirRefusal("sub", before, tc.lstat, tc.err)
			if errors.Is(got, ErrRaced) != tc.raced {
				t.Errorf("syncDirRefusal = %v, want ErrRaced = %v", got, tc.raced)
			}
			if tc.class != nil && !errors.Is(got, tc.class) {
				t.Errorf("syncDirRefusal = %v, want the occupant's own class %v", got, tc.class)
			}
			if !tc.raced && got != tc.err {
				t.Errorf("syncDirRefusal = %v, want the open's own error so the caller classifies", got)
			}
			if !errors.Is(got, tc.err) {
				t.Errorf("syncDirRefusal = %v, lost the open's own error", got)
			}
		})
	}
}

// The refusals are the package's own, so a caller gets one vocabulary for a
// bad path whichever function it reached for.
func TestSyncDir_RefusesBadPaths(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if _, err := SyncDir(""); !errors.Is(err, ErrEmptyPath) {
			t.Errorf("SyncDir(empty) = %v, want ErrEmptyPath", err)
		}
	})

	t.Run("relative", func(t *testing.T) {
		if _, err := SyncDir("relative/dir"); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("SyncDir(relative) = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("nil root", func(t *testing.T) {
		if _, err := SyncDirInRoot(nil, "."); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("SyncDirInRoot(nil root) = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("escaping name is refused by the root", func(t *testing.T) {
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		// On Linux the leaf is opened with a raw openat on its parent, which
		// os.Root's own escape check never sees, so such a name is refused first.
		synced := stubSyncDirFile(t, nil)
		for _, name := range []string{"..", "a/../..", "../escape"} {
			res, err := SyncDirInRoot(root, name)
			if !errors.Is(err, ErrUnsafePath) || res.Durable {
				t.Errorf("SyncDirInRoot(%q) = (%+v, %v), want ErrUnsafePath and no flush", name, res, err)
			}
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushed %d directories, want none", n)
		}
	})

	t.Run("missing directory", func(t *testing.T) {
		res, err := SyncDir(filepath.Join(t.TempDir(), "absent"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("SyncDir(absent) = %v, want fs.ErrNotExist", err)
		}
		if res.Durable {
			t.Errorf("SyncDir(absent).Durable = true, want false")
		}
	})

	t.Run("a regular file is not a directory", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "f.txt")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed write = %v", err)
		}
		_, err := SyncDir(path)
		if !errors.Is(err, ErrNotDirectory) {
			t.Fatalf("SyncDir(regular file) = %v, want ErrNotDirectory", err)
		}
		if nd, ok := errors.AsType[*NotDirectoryError](err); !ok || nd.Mode.IsDir() {
			t.Errorf("errors.As *NotDirectoryError = %v (ok %v), want a non-directory mode", nd, ok)
		}
	})

	t.Run("a final symlink is refused", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "target"), 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
			t.Fatalf("symlink = %v", err)
		}
		if _, err := SyncDir(filepath.Join(dir, "link")); !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDir(symlink to a dir) = %v, want ErrSymlinkTarget", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		if _, err := SyncDirInRoot(root, "link"); !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDirInRoot(symlink to a dir) = %v, want ErrSymlinkTarget", err)
		}
	})
}

// A real directory moved onto the name while it is being opened is the case a
// no-follow open alone cannot see: there is no link to refuse, so the flush
// would acknowledge another directory's entries and report them as the named
// one's durability. The absolute forms pin no ancestor, which is why the
// descriptor is compared with what the check inspected.
func TestSyncDir_RealDirectoryMovedOntoTheNameIsRaced(t *testing.T) {
	synced := stubSyncDirFile(t, nil)
	base := t.TempDir()
	dir, other := filepath.Join(base, "sub"), filepath.Join(base, "other")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
	}
	withPinOpenHook(t, once(func() {
		if err := os.Rename(dir, filepath.Join(base, "sub.moved")); err != nil {
			t.Errorf("move the named directory aside: %v", err)
		}
		if err := os.Rename(other, dir); err != nil {
			t.Errorf("give the name to another real directory: %v", err)
		}
	}))

	res, err := SyncDir(dir)
	if !errors.Is(err, ErrRaced) {
		t.Errorf("SyncDir(a real directory moved onto the name) = %v, want ErrRaced", err)
	}
	if res.Durable {
		t.Errorf("SyncDir(raced).Durable = true, want false")
	}
	if n := len(synced()); n != 0 {
		t.Errorf("flushes = %d, want 0: no directory is flushed once the name changed", n)
	}
	if name, found := FailedName(err); !found || name != dir {
		t.Errorf("FailedName = (%q, %v), want (%q, true)", name, found, dir)
	}
}

// The alias an identity check cannot refuse: the named directory is renamed
// aside and a link to its new name is left behind, so the opened directory is
// the very inode the check inspected while the name was a symlink. Only a
// no-follow open of the final component refuses it, with the same class pair
// both forms answer for a planted link.
func TestSyncDir_AliasToTheRenamedDirectoryIsRefused(t *testing.T) {
	plant := func(t *testing.T, base, dir string) {
		t.Helper()
		if err := os.Rename(dir, filepath.Join(base, "saved")); err != nil {
			t.Errorf("rename the named directory aside: %v", err)
		}
		if err := os.Symlink("saved", dir); err != nil {
			t.Errorf("leave a link to it at the name: %v", err)
		}
	}

	t.Run("absolute", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		withPinOpenHook(t, once(func() { plant(t, base, dir) }))

		_, err := SyncDir(dir)
		if !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDir(an alias to the renamed directory) = %v, want ErrSymlinkTarget", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDir(an alias to the renamed directory) = %v, want ErrRaced too", err)
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})

	t.Run("in root", func(t *testing.T) {
		synced := stubSyncDirFile(t, nil)
		base := t.TempDir()
		dir := filepath.Join(base, "sub")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		withPinOpenHook(t, once(func() { plant(t, base, dir) }))

		_, err = SyncDirInRoot(root, "sub")
		if !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDirInRoot(an alias to the renamed directory) = %v, want ErrSymlinkTarget", err)
		}
		if !errors.Is(err, ErrRaced) {
			t.Errorf("SyncDirInRoot(an alias to the renamed directory) = %v, want ErrRaced too", err)
		}
		if n := len(synced()); n != 0 {
			t.Errorf("flushes = %d, want 0", n)
		}
	})
}

// A real directory moved onto the name reaches the in-root forms too: the
// kernel's no-follow open of the final component has no link to refuse, so
// without the identity confirmation the flush would acknowledge another
// directory's entries under the caller's name.
func TestSyncDirInRoot_RealDirectoryMovedOntoTheNameIsRaced(t *testing.T) {
	synced := stubSyncDirFile(t, nil)
	base := t.TempDir()
	dir, other := filepath.Join(base, "sub"), filepath.Join(base, "other")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("seed mkdir = %v", err)
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatalf("OpenRoot = %v", err)
	}
	defer root.Close()
	withPinOpenHook(t, once(func() {
		if rnErr := os.Rename(dir, filepath.Join(base, "sub.moved")); rnErr != nil {
			t.Errorf("move the named directory aside: %v", rnErr)
		}
		if rnErr := os.Rename(other, dir); rnErr != nil {
			t.Errorf("give the name to another real directory: %v", rnErr)
		}
	}))

	res, err := SyncDirInRoot(root, "sub")
	if !errors.Is(err, ErrRaced) {
		t.Errorf("SyncDirInRoot(a real directory moved onto the name) = %v, want ErrRaced", err)
	}
	if res.Durable {
		t.Errorf("SyncDirInRoot(raced).Durable = true, want false")
	}
	if n := len(synced()); n != 0 {
		t.Errorf("flushes = %d, want 0: no directory is flushed once the name changed", n)
	}
	if name, found := FailedName(err); !found || name != "sub" {
		t.Errorf("FailedName = (%q, %v), want (\"sub\", true)", name, found)
	}
}
