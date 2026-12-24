package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestWriteGivesContentAndRights(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	for _, c := range []struct {
		content string
		umask   int
		mode    fs.FileMode
	}{
		{"first", 0o077, 0o644}, // the umask would take rights away
		{"second", 0, 0o600},    // and here leave too many
		{"", 0o022, 0o640},
	} {
		umask(t, c.umask)
		must(t, WriteFile(path, []byte(c.content), c.mode))
		wantContent(t, path, c.content)
		wantMode(t, path, c.mode)
	}
	wantNoTemp(t, filepath.Dir(path))
}

func TestPendingIsPrivateAndUnseenUntilCommit(t *testing.T) {
	umask(t, 0)
	dir := t.TempDir()
	path := put(t, filepath.Join(dir, "x"), "old")
	p, err := open(t, dir).Create("x", 0o644)
	must(t, err)
	fmt.Fprint(p, "ne")
	fmt.Fprint(p, "w")
	wantContent(t, path, "old")
	left := temps(t, dir)
	if len(left) != 1 {
		t.Fatalf("temporary files: %v", left)
	}
	wantMode(t, filepath.Join(dir, left[0]), 0o600)
	must(t, p.Commit())
	p.Abort()
	wantContent(t, path, "new")
	wantMode(t, path, 0o644)
	wantNoTemp(t, dir)
	wantErr(t, p.Commit(), fs.ErrClosed, path)
	_, err = p.Write([]byte("late"))
	wantErr(t, err, fs.ErrClosed, path)
}

func TestAbortKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	path := put(t, filepath.Join(dir, "x"), "old")
	p, err := open(t, dir).Create("x", 0o600)
	must(t, err)
	fmt.Fprint(p, "new")
	p.Abort()
	wantErr(t, p.Commit(), fs.ErrClosed, path)
	wantContent(t, path, "old")
	wantNoTemp(t, dir)
}

func TestWriteRefusesWhatIsNoFile(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	for name, want := range oddities(t, dir) {
		before, err := os.Lstat(filepath.Join(dir, name))
		must(t, err)
		wantErr(t, d.Write(name, []byte("x"), 0o600), want, filepath.Join(dir, name))
		wantErr(t, WriteFile(filepath.Join(dir, name), []byte("x"), 0o600), want, filepath.Join(dir, name))
		after, err := os.Lstat(filepath.Join(dir, name))
		must(t, err)
		if !os.SameFile(before, after) {
			t.Errorf("%s was replaced", name)
		}
	}
	wantContent(t, filepath.Join(dir, "target"), "target")
	wantContent(t, filepath.Join(dir, "link-out"), "outside")
	wantNoTemp(t, dir)
}

// The promise of the package: a process killed at any moment leaves the whole
// old or the whole new file, and at most one temporary file.
func TestKilledWriterLeavesAWholeFile(t *testing.T) {
	const lanes, kills = 10, 30
	var inTheMiddle atomic.Int32
	t.Cleanup(func() {
		if inTheMiddle.Load() == 0 {
			t.Error("no kill came in the middle of a write")
		}
		t.Logf("%d of %d kills came in the middle of a write", inTheMiddle.Load(), lanes*kills)
	})
	for lane := range lanes {
		t.Run(fmt.Sprint(lane), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			d := open(t, dir)
			must(t, d.Write("x", version(1), 0o600))
			for range kills {
				cmd := startChild(t, "write", dir)
				time.Sleep(rand.N(5 * time.Millisecond))
				must(t, cmd.Process.Kill())
				_ = cmd.Wait()
				content, err := d.Read("x", 1<<20)
				must(t, err)
				wantWhole(t, content)
				left := temps(t, dir)
				if len(left) > 1 {
					t.Errorf("one kill left %v", left)
				}
				inTheMiddle.Add(int32(len(left)))
				must(t, d.Sweep(time.Nanosecond))
				wantNoTemp(t, dir)
			}
		})
	}
}

func childWrites(dir string) error {
	d, err := Open(dir)
	if err != nil {
		return err
	}
	for n := 2; ; n++ {
		if err := d.Write("x", version(n), 0o600); err != nil {
			return err
		}
		if n == 2 {
			fmt.Print("!")
		}
	}
}

func TestWritersAtTheSameTimeLeaveAWholeFile(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	must(t, d.Write("x", version(0), 0o600))
	var writers sync.WaitGroup
	for w := range 8 {
		writers.Go(func() {
			for n := range 25 {
				if err := d.Write("x", version(w*100+n), 0o600); err != nil {
					t.Error(err)
				}
				content, err := d.Read("x", 1<<20)
				if err != nil {
					t.Error(err)
				}
				wantWhole(t, content)
			}
		})
	}
	writers.Wait()
	wantNoTemp(t, dir)
}

// A full disk is played by a limit on the size of files: the write stops in
// the middle.
func TestFailedWriteKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "x"), "old")
	if out, err := child(t, "capped", dir).Output(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	wantContent(t, filepath.Join(dir, "x"), "old")
	wantNoTemp(t, dir)
}

func childCapped(dir string) error {
	d, err := Open(dir)
	if err != nil {
		return err
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1000, Max: 1000}); err != nil {
		return err
	}
	if err := d.Write("x", version(1), 0o600); !errors.Is(err, syscall.EFBIG) {
		return fmt.Errorf("Write: %w", err)
	}
	p, err := d.Create("x", 0o600)
	if err != nil {
		return err
	}
	_, _ = p.Write(version(1)) // a caller that does not look
	if err := p.Commit(); !errors.Is(err, syscall.EFBIG) {
		return fmt.Errorf("Commit after a failed Write: %w", err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: 1000}); err != nil {
		return err
	}
	if err := d.CanWrite(); !errors.Is(err, syscall.EFBIG) {
		return fmt.Errorf("CanWrite: %w", err)
	}
	return nil
}

func TestContentIsSyncedBeforeTheNameAndTheFolderAfter(t *testing.T) {
	path := put(t, filepath.Join(t.TempDir(), "x"), "old")
	var steps []string
	failSync(t, func(isDir bool) error {
		content, err := os.ReadFile(path)
		steps = append(steps, fmt.Sprint(isDir, " ", string(content)))
		return err
	})
	must(t, WriteFile(path, []byte("new"), 0o600))
	if got := strings.Join(steps, ", "); got != "false old, true new" {
		t.Errorf("syncs of a folder, and what the file held then: %s", got)
	}
}

func TestFailedSyncOfTheContentKeepsTheOldFile(t *testing.T) {
	path := put(t, filepath.Join(t.TempDir(), "x"), "old")
	failSync(t, func(bool) error { return syscall.EIO })
	wantErr(t, WriteFile(path, []byte("new"), 0o600), syscall.EIO, path)
	wantContent(t, path, "old")
	wantNoTemp(t, filepath.Dir(path))
}

func TestFailedSyncOfTheFolderIsNotSynced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	failSync(t, onlyFolders(syscall.EIO))
	err := WriteFile(path, []byte("new"), 0o600)
	wantErr(t, err, ErrNotSynced, path)
	wantErr(t, err, syscall.EIO, path)
	wantContent(t, path, "new")
	wantNoTemp(t, dir)
	d := open(t, dir)
	wantErr(t, d.Sync(), ErrNotSynced, dir)
	wantErr(t, d.Remove("x"), ErrNotSynced, path)
	// The file is gone by now, but nil may not come before the sync works.
	wantErr(t, d.Remove("x"), ErrNotSynced, path)
	failSync(t, onlyFolders(nil))
	must(t, d.Remove("x"))
}

func TestFolderWithoutSyncCountsAsSynced(t *testing.T) {
	proc, err := os.Open("/proc")
	must(t, err)
	defer proc.Close()
	if err := proc.Sync(); !errors.Is(err, syscall.EINVAL) {
		t.Skipf("/proc answers %v here", err)
	}
	must(t, open(t, "/proc").Sync())
	path := filepath.Join(t.TempDir(), "x")
	failSync(t, onlyFolders(syscall.ENOTSUP))
	must(t, WriteFile(path, nil, 0o600))
}

func TestNamesStayInsideTheFolder(t *testing.T) {
	base := t.TempDir()
	dir, outside := filepath.Join(base, "dir"), filepath.Join(base, "outside")
	must(t, os.MkdirAll(filepath.Join(dir, "a"), 0o700))
	must(t, os.Mkdir(outside, 0o700))
	must(t, os.Symlink("a", filepath.Join(dir, "in")))
	must(t, os.Symlink("../outside", filepath.Join(dir, "out")))
	must(t, os.Symlink(outside, filepath.Join(dir, "out-full")))
	d := open(t, dir)
	for name, want := range map[string]error{
		"../outside/x": ErrOutside, "..": ErrOutside, "a/../../x": ErrOutside, outside + "/x": ErrOutside,
		"out/x": ErrOutside, "out-full/x": ErrOutside,
		"": ErrNotFile, ".": ErrNotFile, "a/..": ErrNotFile,
		"missing/x": fs.ErrNotExist, "nul\x00": syscall.EINVAL,
	} {
		path := filepath.Join(dir, name)
		wantErr(t, d.Write(name, []byte("x"), 0o600), want, path)
		_, err := d.Read(name, 10)
		wantErr(t, err, want, path)
		_, err = d.TryLock(name)
		wantErr(t, err, want, path)
		if want != fs.ErrNotExist {
			wantErr(t, d.Remove(name), want, path)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Errorf("outside the folder: %v", entries)
	}
	must(t, d.Write("in/x", []byte("inside"), 0o600))
	must(t, d.Write("a/../y", []byte("inside"), 0o600))
	wantContent(t, filepath.Join(dir, "a", "x"), "inside")
	wantContent(t, filepath.Join(dir, "y"), "inside")
	must(t, d.Write("a/x", []byte("again"), 0o600))
	wantContent(t, filepath.Join(dir, "a", "x"), "again")
}

func TestSwappedFolderChangesNothing(t *testing.T) {
	base := t.TempDir()
	dir, trap := filepath.Join(base, "dir"), filepath.Join(base, "trap")
	must(t, os.MkdirAll(filepath.Join(dir, "a"), 0o700))
	must(t, os.MkdirAll(filepath.Join(trap, "a"), 0o700))
	d := open(t, dir)
	p, err := d.Create("a/x", 0o600)
	must(t, err)
	fmt.Fprint(p, "ours")
	swap := func(path, moved string) {
		must(t, os.Rename(path, moved))
		must(t, os.Symlink(filepath.Join(trap, strings.TrimPrefix(path, dir)), path))
	}
	swap(filepath.Join(dir, "a"), filepath.Join(dir, "a-moved"))
	d.Close() // a Pending does not need it
	must(t, p.Commit())
	wantContent(t, filepath.Join(dir, "a-moved", "x"), "ours")

	d = open(t, dir)
	swap(dir, filepath.Join(base, "moved"))
	must(t, d.Write("y", []byte("ours"), 0o600))
	wantContent(t, filepath.Join(base, "moved", "y"), "ours")
	for _, folder := range []string{trap, filepath.Join(trap, "a")} {
		entries, err := os.ReadDir(folder)
		must(t, err)
		if folder == trap && len(entries) != 1 || folder != trap && len(entries) > 0 {
			t.Errorf("in the trap: %v", entries)
		}
	}
}
