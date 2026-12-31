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
	"time"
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

// A file moved to its own name, or to a second name it has already, is not lost.
func TestRenameNoReplaceOntoItself(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		file, second := put(t, filepath.Join(dir, "file"), "text"), filepath.Join(dir, "second")
		if err := RenameNoReplace(file, file); !errors.Is(err, fs.ErrExist) {
			t.Errorf("a move to its own name = %v, want fs.ErrExist", err)
		}
		wantFile(t, file, "text")
		if err := os.Link(file, second); err != nil {
			t.Fatal(err)
		}
		if err := RenameNoReplace(file, second); !errors.Is(err, fs.ErrExist) {
			t.Errorf("a move to its second name = %v, want fs.ErrExist", err)
		}
		wantFile(t, file, "text")
		wantFile(t, second, "text")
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

// What a server or another program does between the link and the removal.
func TestAMoveByLinkLosesNoFile(t *testing.T) {
	kernels, link := renameat2, linkat
	t.Cleanup(func() { renameat2, linkat = kernels, link })
	renameat2 = func(*os.File, string, *os.File, string) syscall.Errno { return syscall.EINVAL }
	for name, c := range map[string]struct {
		during   func(t *testing.T, from string)
		from, to string
	}{
		"nothing else": {func(*testing.T, string) {}, "", "old"},
		"somebody removed the old name": {func(t *testing.T, from string) {
			if err := os.Remove(from); err != nil {
				t.Error(err)
			}
		}, "", "old"},
		"another program saved a new file there": {func(t *testing.T, from string) {
			if err := os.Rename(put(t, from+".new", "new"), from); err != nil {
				t.Error(err)
			}
		}, "new", "old"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			from, to := put(t, filepath.Join(dir, "from"), "old"), filepath.Join(dir, "to")
			linkat = func(fromDir *os.File, a string, toDir *os.File, b string) syscall.Errno {
				errno := link(fromDir, a, toDir, b)
				c.during(t, from)
				return errno
			}
			if err := RenameNoReplace(from, to); err != nil {
				t.Errorf("the move = %v", err)
			}
			wantFile(t, from, c.from)
			wantFile(t, to, c.to)
		})
	}
}

// An old name that stays is told, and the file is under both.
func TestAMoveByLinkTellsOfAnOldNameThatStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may remove every name")
	}
	kernels := renameat2
	t.Cleanup(func() { renameat2 = kernels })
	renameat2 = func(*os.File, string, *os.File, string) syscall.Errno { return syscall.EINVAL }
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	from, to := put(t, filepath.Join(locked, "from"), "old"), filepath.Join(dir, "to")
	if err := os.Chmod(locked, 0o500); err != nil { //nolint:gosec // a folder nobody can write
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // for its removal
	if err := RenameNoReplace(from, to); !errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrExist) {
		t.Errorf("the move = %v, want fs.ErrPermission", err)
	}
	wantFile(t, from, "old")
	wantFile(t, to, "old")
}

// A FIFO where a folder is expected must not hang the call.
func TestRenameNoReplaceDoesNotWaitForAFIFO(t *testing.T) {
	dir := t.TempDir()
	from, fifo := put(t, filepath.Join(dir, "from"), "x"), filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done := make(chan error, 2)
	go func() {
		done <- RenameNoReplace(from, filepath.Join(fifo, "x"))
		done <- RenameNoReplaceInRoot(root, "from", "fifo/x")
	}()
	for range 2 {
		select {
		case err := <-done:
			if CauseOf(err) != CauseNotDirectory {
				t.Errorf("a move below a FIFO = %v, want it no folder", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the move waits for the FIFO")
		}
	}
}

func TestMoveAside(t *testing.T) {
	bothWays(t, func(t *testing.T, dir string) {
		orig := asideNow
		t.Cleanup(func() { asideNow = orig })
		at := time.Date(2026, 12, 31, 4, 15, 0, 0, time.FixedZone("x", 3600))
		asideNow = func() time.Time { return at }
		path := filepath.Join(dir, "state.json")
		put(t, path+".unreadable", "another program's")
		for i := range maxAside {
			put(t, path+".unreadable-176723970000000000"+strconv.Itoa(i), "of an older version") // not counted
		}
		var all []string
		for i, want := range []string{"20261231T031500Z", "20261231T031501Z", "20261231T031502Z", "20270101T031500Z", "20270101T031501Z"} {
			if i == 3 {
				at = at.AddDate(0, 0, 1)
			}
			put(t, path, strconv.Itoa(i))
			got, err := MoveAside(path)
			if err != nil || got != path+".unreadable-"+want {
				t.Fatalf("MoveAside number %d = %q, %v, want %s", i, got, err, want)
			}
			all = append(all, got)
		}
		at = at.AddDate(1, 0, 0)
		put(t, path, "5")
		if got, err := MoveAside(path); !errors.Is(err, fs.ErrExist) || got != "" {
			t.Errorf("the sixth MoveAside = %q, %v, want fs.ErrExist", got, err)
		}
		for i, name := range append(all, path) {
			wantFile(t, name, strconv.Itoa(i))
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := MoveAside(path); !errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
			t.Errorf("MoveAside of nothing beside five = %v, want fs.ErrNotExist", err)
		}
		wantFile(t, path+".unreadable", "another program's")
		if _, err := MoveAside(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("MoveAside of nothing = %v, want fs.ErrNotExist", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		put(t, filepath.Join(dir, "other.json"), "x")
		if got, err := MoveAsideInRoot(root, "other.json"); err != nil || got != "other.json.unreadable-20280101T031500Z" {
			t.Errorf("MoveAsideInRoot = %q, %v", got, err)
		}
	})
}
