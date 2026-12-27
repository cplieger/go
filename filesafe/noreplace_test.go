package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// bothWays runs a test with the kernel's rename and with a filesystem that has none.
func bothWays(t *testing.T, test func(t *testing.T, dir string)) {
	t.Helper()
	t.Run("rename", func(t *testing.T) { test(t, t.TempDir()) })
	t.Run("link", func(t *testing.T) {
		kernels := renameat2
		t.Cleanup(func() { renameat2 = kernels })
		renameat2 = func(*os.File, string, *os.File, string) syscall.Errno { return syscall.EINVAL }
		test(t, t.TempDir())
	})
}

func put(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func wantFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if want == "" {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s holds %q, %v, want nothing there", filepath.Base(path), got, err)
		}
		return
	}
	if err != nil || string(got) != want {
		t.Errorf("%s holds %q, %v, want %q", filepath.Base(path), got, err, want)
	}
}

func TestRenameNoReplace(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		sub := filepath.Join(dir, "sub")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		from, to := put(t, filepath.Join(dir, "from"), "new"), filepath.Join(sub, "to")
		if err := RenameNoReplace(from, to); err != nil {
			t.Fatal(err)
		}
		wantFile(t, from, "")
		wantFile(t, to, "new")
		if fi, err := os.Stat(to); err != nil || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
			t.Errorf("the moved file has another name left: %+v, %v", fi, err)
		}

		put(t, from, "second")
		err := RenameNoReplace(from, to)
		if name, _ := FailedName(err); !errors.Is(err, fs.ErrExist) || name != to || strings.Contains(err.Error(), dir) {
			t.Errorf("a move to a taken name = %v, want fs.ErrExist for the taken name, no path in its text", err)
		}
		wantFile(t, from, "second")
		wantFile(t, to, "new")

		if err := RenameNoReplace(filepath.Join(dir, "missing"), filepath.Join(dir, "x")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a move of nothing = %v, want fs.ErrNotExist", err)
		}
		if err := RenameNoReplace(from, filepath.Join(dir, "missing", "x")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a move into a missing folder = %v, want fs.ErrNotExist", err)
		}
		if err := RenameNoReplace("from", to); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("a relative path = %v, want ErrUnsafePath", err)
		}
	})
}

// A symlink that dangles is a taken name too, which a check with Stat overlooks.
func TestRenameNoReplaceSeesADanglingLink(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		from, to := put(t, filepath.Join(dir, "from"), "new"), filepath.Join(dir, "to")
		if err := os.Symlink("nowhere", to); err != nil {
			t.Fatal(err)
		}
		if err := RenameNoReplace(from, to); !errors.Is(err, fs.ErrExist) {
			t.Errorf("a move onto a dangling link = %v, want fs.ErrExist", err)
		}
		wantFile(t, from, "new")
	})
}

func TestRenameNoReplaceOfAFolderAndALink(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		folder, link := filepath.Join(dir, "folder"), filepath.Join(dir, "link")
		if err := errors.Join(os.Mkdir(folder, 0o700), os.Symlink("folder", link)); err != nil {
			t.Fatal(err)
		}
		for _, from := range []string{folder, link} {
			err := RenameNoReplace(from, from+"2")
			_, moved := os.Lstat(from + "2")
			if strings.HasSuffix(t.Name(), "/rename") {
				if err != nil || moved != nil {
					t.Errorf("a move of %s = %v, %v", filepath.Base(from), err, moved)
				}
			} else if !errors.Is(err, ErrNoReplaceUnsupported) || moved == nil {
				t.Errorf("a move of %s without the rename = %v, want ErrNoReplaceUnsupported and nothing moved", filepath.Base(from), err)
			}
		}
	})
}

func TestRenameNoReplaceInRoot(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		put(t, filepath.Join(dir, "from"), "new")
		if err := os.Symlink(t.TempDir(), filepath.Join(dir, "out")); err != nil {
			t.Fatal(err)
		}
		for _, to := range []string{"../x", "/x", "out/x", ".", ""} {
			if err := RenameNoReplaceInRoot(root, "from", to); err == nil {
				t.Errorf("a move to %q inside a root is done", to)
			}
		}
		if err := RenameNoReplaceInRoot(nil, "from", "to"); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("a nil root = %v, want ErrUnsafePath", err)
		}
		if err := RenameNoReplaceInRoot(root, "from", "to"); err != nil {
			t.Fatal(err)
		}
		wantFile(t, filepath.Join(dir, "to"), "new")
	})
}

// Of twenty programs that want one name, one gets it, and nobody's file is lost.
func TestRenameNoReplace_ConcurrentMovesLoseNothing(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		var won atomic.Int32
		var wg sync.WaitGroup
		for i := range 20 {
			from := put(t, filepath.Join(dir, strconv.Itoa(i)), strconv.Itoa(i))
			wg.Go(func() {
				switch err := RenameNoReplace(from, filepath.Join(dir, "one")); {
				case err == nil:
					won.Add(1)
				case !errors.Is(err, fs.ErrExist):
					t.Errorf("move %s: %v", from, err)
				}
			})
		}
		wg.Wait()
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 20 || won.Load() != 1 {
			t.Errorf("%d moves won and %d files are left, %v; want one and all 20", won.Load(), len(entries), err)
		}
	})
}

func TestMoveAside(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		path := filepath.Join(dir, "state.json")
		for i, want := range []string{".corrupt", ".corrupt.1", ".corrupt.2"} {
			put(t, path, strconv.Itoa(i))
			if got, err := MoveAside(path, ".corrupt", 3); err != nil || got != path+want {
				t.Fatalf("MoveAside number %d = %q, %v, want %s", i, got, err, want)
			}
		}
		put(t, path, "3")
		if got, err := MoveAside(path, ".corrupt", 3); !errors.Is(err, fs.ErrExist) || got != "" {
			t.Errorf("MoveAside past the limit = %q, %v, want fs.ErrExist", got, err)
		}
		for i, name := range []string{".corrupt", ".corrupt.1", ".corrupt.2", ""} {
			wantFile(t, path+name, strconv.Itoa(i))
		}
		if _, err := MoveAside(filepath.Join(dir, "missing"), ".corrupt", 3); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("MoveAside of nothing = %v, want fs.ErrNotExist", err)
		}
		for _, bad := range []struct {
			suffix string
			limit  int
		}{{"", 1}, {"/x", 1}, {".x\x00", 1}, {".x", 0}} {
			if _, err := MoveAside(path, bad.suffix, bad.limit); !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("MoveAside with %+v = %v, want ErrInvalidArgument", bad, err)
			}
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if got, err := MoveAsideInRoot(root, "state.json", ".old", 1); err != nil || got != "state.json.old" {
			t.Errorf("MoveAsideInRoot = %q, %v, want state.json.old", got, err)
		}
	})
}
