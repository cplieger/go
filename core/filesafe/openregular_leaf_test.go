package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestOpenRegularInRootNoFollow_LinkToTheSameInodePlantedWhileOpeningIsRaced
// is the window an identity check cannot close: the name becomes a symlink to
// a second name for the very file the check saw, so the opened descriptor is
// that file and every comparison passes while the name was a link. The leaf is
// opened with openat(2) and O_NOFOLLOW on its parent's descriptor, so the
// kernel refuses it.
func TestOpenRegularInRootNoFollow_LinkToTheSameInodePlantedWhileOpeningIsRaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	alias := filepath.Join(dir, "alias.bin")
	if err := os.Link(path, alias); err != nil {
		t.Fatalf("hard link the file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	withPinOpenHook(t, once(func() {
		if rmErr := os.Remove(path); rmErr != nil {
			t.Errorf("remove the name: %v", rmErr)
		}
		if lnErr := os.Symlink("alias.bin", path); lnErr != nil {
			t.Errorf("point the name at the alias: %v", lnErr)
		}
	}))

	f, _, err := OpenRegularInRootNoFollow(root, "data.bin")
	if err == nil {
		_ = f.Close()
	}
	if !errors.Is(err, ErrRaced) {
		t.Errorf("OpenRegularInRootNoFollow with a link to the same inode planted = %v, want ErrRaced", err)
	}
}

// TestOpenRegularInRootNoFollow_RefusalNamesTheWholeName pins the diagnostic
// the strict leaf open must not narrow: openat(2) receives the final element
// alone, so a refusal on a nested name has to report the name the caller gave.
func TestOpenRegularInRootNoFollow_RefusalNamesTheWholeName(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "sub", "data.bin")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	withPinOpenHook(t, once(func() {
		if rmErr := os.Remove(path); rmErr != nil {
			t.Errorf("remove the name: %v", rmErr)
		}
		if lnErr := os.Symlink("gone.bin", path); lnErr != nil {
			t.Errorf("point the name at a link: %v", lnErr)
		}
	}))

	f, _, err := OpenRegularInRootNoFollow(root, "sub/data.bin")
	if err == nil {
		_ = f.Close()
		t.Fatalf("OpenRegularInRootNoFollow over a planted link = nil, want a refusal")
	}
	var pErr *fs.PathError
	if !errors.As(err, &pErr) {
		t.Fatalf("errors.As *fs.PathError on %v = false, want the open's own error", err)
	}
	if pErr.Path != filepath.Join("sub", "data.bin") {
		t.Errorf("PathError.Path = %q, want %q", pErr.Path, filepath.Join("sub", "data.bin"))
	}
}

// TestOpenRegularInRootNoFollow_SymlinkedAncestorStillResolves pins what the
// strict leaf open does not change: only the final component is refused, and a
// symlinked directory above it resolves inside the root as it always has.
func TestOpenRegularInRootNoFollow_SymlinkedAncestorStillResolves(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real", "data.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "live")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	f, _, err := OpenRegularInRootNoFollow(root, "live/data.bin")
	if err != nil {
		t.Fatalf("OpenRegularInRootNoFollow through a symlinked ancestor = %v, want nil", err)
	}
	defer func() { _ = f.Close() }()
}

// TestOpenLeafAt_RefusesALinkWithTheKernelsOwnErrno is the helper-level oracle
// for the no-follow open: nothing is returned and the error is the one this
// kernel answers for a no-follow open of the very same fixture, so the
// assertion is not one platform's choice of errno written into the test.
func TestOpenLeafAt_RefusesALinkWithTheKernelsOwnErrno(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "target.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	link := filepath.Join(dir, "link.bin")
	if err := os.Symlink("target.bin", link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	parent, err := openDirPathInRoot(root, ".")
	if err != nil {
		t.Fatalf("openDirPathInRoot: %v", err)
	}
	defer func() { _ = parent.Close() }()

	f, err := openLeafAt(parent, "link.bin", "link.bin", os.O_RDONLY)
	if f != nil {
		_ = f.Close()
		t.Errorf("openLeafAt over a symlink returned a *os.File, want nil")
	}
	want := noFollowErrno(t, link)
	if !errors.Is(err, want) {
		t.Errorf("openLeafAt(link.bin) = %v, want the kernel's %v", err, want)
	}
}

// TestOpenLeafAt_RetriesAnInterruptedOpen pins the EINTR retry: a signal
// delivered during the open is not a verdict on the name, so the open is
// repeated and the caller never sees EINTR.
func TestOpenLeafAt_RetriesAnInterruptedOpen(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	parent, err := openDirPathInRoot(root, ".")
	if err != nil {
		t.Fatalf("openDirPathInRoot: %v", err)
	}
	defer func() { _ = parent.Close() }()

	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	calls := 0
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		calls++
		if calls == 1 {
			return -1, syscall.EINTR
		}
		return orig(dirfd, path, flags, mode)
	}

	f, err := openLeafAt(parent, "data.bin", "data.bin", os.O_RDONLY)
	if err != nil {
		t.Errorf("openLeafAt after one EINTR = %v, want nil", err)
	}
	defer func() { _ = f.Close() }()
	if calls != 2 {
		t.Errorf("openat calls = %d, want 2: the interrupted open was not retried", calls)
	}
}

// TestOpenRegularInRootNoFollow_NestedSuccessNamesTheWholeName pins the
// returned handle's Name: openat(2) is given the base alone, so a handle named
// after it would address the process's working directory when a caller reuses
// it.
func TestOpenRegularInRootNoFollow_NestedSuccessNamesTheWholeName(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tenant"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tenant", "key"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	f, _, err := OpenRegularInRootNoFollow(root, "tenant/key")
	if err != nil {
		t.Fatalf("OpenRegularInRootNoFollow = %v, want nil", err)
	}
	defer func() { _ = f.Close() }()
	if want := filepath.Join(dir, "tenant", "key"); f.Name() != want {
		t.Errorf("f.Name() = %q, want %q", f.Name(), want)
	}
}

// TestOpenRegularInRootNoFollow_SearchOnlyParentStillReads is why the leaf's
// parent is opened for openat(2) alone: a directory whose mode grants search
// but not read cannot be reopened read-only, while an openat(2) through it
// works. Root bypasses directory read permission, so the case can only fail
// under an unprivileged uid.
func TestOpenRegularInRootNoFollow_SearchOnlyParentStillReads(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory read permission, so this case cannot fail here")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	// After the root is open: os.OpenRoot itself needs to open the directory.
	if err := os.Chmod(dir, 0o100); err != nil {
		t.Fatalf("make the directory search-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	f, _, err := OpenRegularInRootNoFollow(root, "data.bin")
	if err != nil {
		t.Fatalf("OpenRegularInRootNoFollow through a search-only parent = %v, want nil", err)
	}
	defer func() { _ = f.Close() }()
}

// TestConfirmRegularOpen_ChecksTypeBeforeIdentity pins the order of the two
// post-open arms. os.SameFile compares device and inode alone, so an inode
// number a FIFO took over after the original lost its last link would pass the
// identity check and the descriptor would be returned as a regular file.
// os.SameFile type-asserts its arguments, so a fabricated FileInfo can never
// reach the identity arm, which is what makes the type arm testable.
func TestConfirmRegularOpen_ChecksTypeBeforeIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}

	t.Run("a non-regular descriptor", func(t *testing.T) {
		err := confirmRegularOpen(before, fixedFileInfo{mode: os.ModeNamedPipe | 0o600}, "data.bin")
		if !errors.Is(err, ErrRaced) {
			t.Fatalf("confirmRegularOpen(FIFO) = %v, want ErrRaced", err)
		}
		ne, ok := errors.AsType[*NameError](err)
		if !ok {
			t.Fatalf("err = %v, want a *NameError", err)
		}
		if ne.Detail != "the opened file is not a regular file" {
			t.Errorf("Detail = %q, want the type arm's reason", ne.Detail)
		}
		if name, found := FailedName(err); !found || name != "data.bin" {
			t.Errorf("FailedName = (%q, %v), want (\"data.bin\", true)", name, found)
		}
	})

	t.Run("a regular descriptor that is another file", func(t *testing.T) {
		err := confirmRegularOpen(before, fixedFileInfo{mode: 0o600}, "data.bin")
		if !errors.Is(err, ErrRaced) {
			t.Fatalf("confirmRegularOpen(another regular file) = %v, want ErrRaced", err)
		}
		ne, ok := errors.AsType[*NameError](err)
		if !ok {
			t.Fatalf("err = %v, want a *NameError", err)
		}
		if ne.Detail != "the file at the name was replaced" {
			t.Errorf("Detail = %q, want the identity arm's reason", ne.Detail)
		}
	})

	t.Run("the descriptor the check inspected", func(t *testing.T) {
		if err := confirmRegularOpen(before, before, "data.bin"); err != nil {
			t.Errorf("confirmRegularOpen(the same file) = %v, want nil", err)
		}
	})
}
