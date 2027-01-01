package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A look that fails says so, and not that somebody has changed the file.
func TestStillExpected_aLookThatFails(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Nobody can open a socket's name (ENXIO), root neither.
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	t.Chdir(dir)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: "s"}); err != nil {
		t.Fatal(err)
	}
	seen, err := root.Lstat("s")
	if err != nil {
		t.Fatal(err)
	}
	c := &cfg{expectSet: true, expect: seen}
	if err := c.stillExpected(root, "s", "s"); err == nil || errors.Is(err, ErrRaced) || !errors.Is(err, syscall.ENXIO) {
		t.Errorf("a look that fails at the same file = %v, want ENXIO and no ErrRaced", err)
	}
	c.expect = nil
	if err := c.stillExpected(root, "s", "s"); !errors.Is(err, ErrRaced) {
		t.Errorf("a look that fails where nothing may be = %v, want ErrRaced", err)
	}
}

// A filesystem without hard links looks first and renames then.
func TestWithExpected_withoutHardLinks(t *testing.T) {
	old := rootLink
	rootLink = func(*os.Root, string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	t.Cleanup(func() { rootLink = old })
	path := filepath.Join(t.TempDir(), "key")
	if _, err := WriteFile(t.Context(), path, []byte("first"), WithExpected(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(t.Context(), path, []byte("second"), WithExpected(nil)); !errors.Is(err, ErrRaced) {
		t.Errorf("a write over a file that came = %v, want ErrRaced", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "first" {
		t.Errorf("the path holds %q, %v", got, err)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*")); err != nil || len(left) != 1 {
		t.Errorf("left: %v, %v", left, err)
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		t.Error("the first write is gone")
	}
}

// Two files can have been written in the same moment.
func TestUnchanged_twoFilesOfOneMoment(t *testing.T) {
	then := time.Now().Truncate(time.Second)
	stat := func(name string) os.FileInfo {
		path := filepath.Join(t.TempDir(), name)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Chtimes(path, then, then)); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	a, b := stat("a"), stat("b")
	if unchanged(a, b) || !unchanged(a, a) {
		t.Error("another file of the same moment counts as the same one, or the same one does not")
	}
}

// A rename would replace whatever came after the look, so a file that is new takes its name by
// a link.
func TestWithExpected_aNewFileIsNeverRenamed(t *testing.T) {
	old := rootRename
	rootRename = func(root *os.Root, from, to string) error {
		t.Error("a new file is renamed into place")
		return old(root, from, to)
	}
	t.Cleanup(func() { rootRename = old })
	path := filepath.Join(t.TempDir(), "key")
	if res, err := WriteFile(t.Context(), path, []byte("one"), WithMode(0o600), WithExpected(nil)); err != nil || !res.Durable {
		t.Errorf("WriteFile = %+v, %v", res, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode() != 0o600 || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Errorf("the file: %v, %v, want one name and 0600", fi, err)
	}
}
