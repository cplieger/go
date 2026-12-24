package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestOpenWantsAFolder(t *testing.T) {
	dir := t.TempDir()
	oddities(t, dir)
	must(t, os.Symlink("folder", filepath.Join(dir, "link-folder")))
	for name, want := range map[string]error{
		"target": ErrNotFolder, "pipe": ErrNotFolder, "socket": ErrNotFolder, "missing": fs.ErrNotExist,
	} {
		_, err := Open(filepath.Join(dir, name))
		wantErr(t, err, want, filepath.Join(dir, name))
	}
	// Whoever sets up the machine may put a link there.
	must(t, open(t, filepath.Join(dir, "link-folder")).Write("x", []byte("x"), 0o600))
	wantContent(t, filepath.Join(dir, "folder", "x"), "x")
	for _, f := range []func(string) (*Dir, error){Open, Private} {
		_, err := f("")
		wantErr(t, err, fs.ErrInvalid, "")
	}
}

func TestInLeavesTheRootToTheCaller(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir + "/")
	must(t, err)
	defer root.Close()
	d := In(root)
	if d.Path() != dir {
		t.Errorf("Path %q, want %q", d.Path(), dir)
	}
	must(t, d.Write("x", nil, 0o600))
	must(t, d.Close())
	_, err = root.Stat("x")
	must(t, err)
}

func TestPrivateMakesTheFolderAndThoseAbove(t *testing.T) {
	base := t.TempDir()
	umask(t, 0o200) // takes from what is made and has to be put right
	var synced int
	failSync(t, func(bool) error { synced++; return nil })
	path := filepath.Join(base, "a", "b", "c")
	d, err := Private(path)
	must(t, err)
	defer d.Close()
	for p := path; p != base; p = filepath.Dir(p) {
		wantMode(t, p, 0o700)
	}
	if synced != 3 {
		t.Errorf("%d folders synced for 3 new names", synced)
	}

	// What is there stays as it is, and is synced for whoever made it.
	must(t, os.Chmod(path, 0o750))
	again, err := Private(path)
	must(t, err)
	defer again.Close()
	wantMode(t, path, 0o750)
	if synced != 4 {
		t.Errorf("a folder that was there: %d syncs", synced-3)
	}
	must(t, again.Write("key", []byte("k"), 0o600))
	wantContent(t, filepath.Join(path, "key"), "k")
}

func TestPrivateRefuses(t *testing.T) {
	dir := letIn(t)
	oddities(t, dir)
	must(t, os.Symlink("folder", filepath.Join(dir, "link-folder")))
	must(t, os.Mkdir(filepath.Join(dir, "open"), 0o700))
	must(t, os.Chmod(filepath.Join(dir, "open"), 0o707))
	want := map[string]error{
		"link": ErrLink, "link-out": ErrLink, "link-dangling": ErrLink, "link-folder": ErrLink,
		"link-dangling/x": ErrLink, "target/x": ErrNotFolder,
		"target": ErrNotFolder, "pipe": ErrNotFolder, "socket": ErrNotFolder,
		"open": ErrOpenToWrite,
	}
	if os.Geteuid() == 0 {
		must(t, os.Mkdir(filepath.Join(dir, "foreign"), 0o700))
		must(t, os.Chown(filepath.Join(dir, "foreign"), stranger, stranger))
		want["foreign"] = ErrNotOurs
	}
	for name, want := range want {
		_, err := Private(filepath.Join(dir, name))
		path := filepath.Join(dir, name)
		if filepath.Base(name) == "x" {
			path = filepath.Dir(path)
		}
		wantErr(t, err, want, path)
	}
	wantMode(t, filepath.Join(dir, "open"), 0o707)

	// To an app that is not root the folder is closed. The error still says why.
	needRoot(t)
	foreign := filepath.Join(dir, "foreign")
	must(t, os.Chown(foreign, stranger-1, stranger-1))
	asStranger(t, func() {
		_, err := Private(foreign)
		wantErr(t, err, ErrNotOurs, foreign)
	})
}

// Somebody exchanges the folder for a link to another one again and again.
// Private may refuse, but never open what is behind the link.
func TestPrivateNeverFollowsAPlantedLink(t *testing.T) {
	number, ok := map[string]uintptr{"amd64": 316, "arm64": 276}[runtime.GOARCH]
	if !ok {
		t.Skip("no number for renameat2 here")
	}
	dir := t.TempDir()
	path, link := filepath.Join(dir, "x"), filepath.Join(dir, "link")
	must(t, os.Mkdir(path, 0o700))
	must(t, os.Mkdir(filepath.Join(dir, "other"), 0o700))
	must(t, os.Symlink("other", link))
	other, err := os.Stat(link)
	must(t, err)
	a, err := syscall.BytePtrFromString(path)
	must(t, err)
	b, err := syscall.BytePtrFromString(link)
	must(t, err)
	exchange := func() {
		const here, exchange = -100, 2
		at := here
		_, _, errno := syscall.Syscall6(number, uintptr(at), uintptr(unsafe.Pointer(a)),
			uintptr(at), uintptr(unsafe.Pointer(b)), exchange, 0)
		if errno != 0 {
			panic(errno)
		}
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-stopped }()
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				exchange()
			}
		}
	}()
	opened, refused := 0, 0
	for end := time.Now().Add(time.Second); time.Now().Before(end) || opened == 0 || refused == 0; {
		d, err := Private(path)
		// ErrNotFolder when the link is gone again before os.Root can read it.
		if errors.Is(err, ErrLink) || errors.Is(err, ErrNotFolder) {
			refused++
			continue
		}
		must(t, err)
		opened++
		info, err := d.root.Stat(".")
		must(t, err)
		if os.SameFile(info, other) {
			t.Fatal("opened the folder behind the link")
		}
		must(t, d.Close())
	}
}

func TestPrivateManyAtTheSameMoment(t *testing.T) {
	base := t.TempDir()
	for range 50 {
		path := filepath.Join(base, "a", "b", "c")
		var starts sync.WaitGroup
		for range 8 {
			starts.Go(func() {
				d, err := Private(path)
				if err != nil {
					t.Error(err)
					return
				}
				d.Close()
			})
		}
		starts.Wait()
		must(t, os.RemoveAll(filepath.Join(base, "a")))
	}
}

func TestPrivateFromTheWorkingFolderAndAtTheTop(t *testing.T) {
	t.Chdir(t.TempDir())
	d, err := Private("x/y")
	must(t, err)
	must(t, d.Close())
	if !filepath.IsAbs(d.Path()) {
		t.Errorf("Path %q is not full", d.Path())
	}
	wantMode(t, "x/y", 0o700)
	d, err = Private(".")
	must(t, err)
	must(t, d.Close())
	if os.Geteuid() == 0 {
		d, err = Private("/")
		must(t, err)
		must(t, d.Close())
	} else {
		_, err = Private("/")
		wantErr(t, err, ErrNotOurs, "/")
	}
}

func TestRemoveTakesOnlyFiles(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	for name, want := range oddities(t, dir) {
		wantErr(t, d.Remove(name), want, filepath.Join(dir, name))
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s is gone: %v", name, err)
		}
	}
	must(t, d.Remove("target"))
	must(t, d.Remove("target"))
	must(t, d.Remove("no-folder/x"))
	if _, err := os.Lstat(filepath.Join(dir, "target")); err == nil {
		t.Error("the file is still there")
	}
}

func TestCanWriteTriesIt(t *testing.T) {
	dir := letIn(t)
	d := open(t, dir)
	must(t, d.CanWrite())
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) > 0 {
		t.Errorf("left over: %v", entries)
	}
	if err := open(t, "/proc").CanWrite(); err == nil {
		t.Error("/proc can be written to")
	}
	failSync(t, func(bool) error { return syscall.EIO })
	wantErr(t, d.CanWrite(), syscall.EIO, dir)
	wantNoTemp(t, dir)
	asStranger(t, func() { wantErr(t, d.CanWrite(), fs.ErrPermission, dir) })
}

func TestSweepTakesOldLeftOversOnly(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	old := time.Now().Add(-2 * time.Hour)
	age := func(name string) { must(t, os.Chtimes(filepath.Join(dir, name), old, old)) }
	must(t, os.Mkdir(filepath.Join(dir, "sub"), 0o700))
	for _, name := range []string{
		".atomicfile-1.tmp", ".atomicfile-notes.tmp", ".atomicfile-.tmp", "x.tmp",
		"sub/.atomicfile-2.tmp",
	} {
		put(t, filepath.Join(dir, name), "x")
		age(name)
	}
	must(t, os.Mkdir(filepath.Join(dir, ".atomicfile-3.tmp"), 0o700))
	age(".atomicfile-3.tmp")
	must(t, os.Symlink("x.tmp", filepath.Join(dir, ".atomicfile-4.tmp")))
	p, err := d.Create("busy", 0o600)
	must(t, err)

	wantErr(t, d.Sweep(0), fs.ErrInvalid, dir)
	must(t, d.Sweep(time.Hour))
	want := []string{
		".atomicfile-.tmp", ".atomicfile-3.tmp", ".atomicfile-4.tmp", ".atomicfile-notes.tmp",
		p.temp, "sub", "x.tmp",
	}
	slices.Sort(want)
	var got []string
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("left are %v, want %v", got, want)
	}
	must(t, p.Commit())
	if _, err := os.Lstat(filepath.Join(dir, "sub", ".atomicfile-2.tmp")); err != nil {
		t.Error(err)
	}
}

func TestSweepGoesOnAfterAFailure(t *testing.T) {
	needRoot(t)
	dir := letIn(t)
	must(t, os.Chmod(dir, 0o777|fs.ModeSticky)) // here only its owner removes a file
	d := open(t, dir)
	names := []string{".atomicfile-1.tmp", ".atomicfile-2.tmp", ".atomicfile-3.tmp"}
	for _, name := range names {
		put(t, filepath.Join(dir, name), "x")
	}
	must(t, os.Chown(filepath.Join(dir, names[2]), stranger, stranger))
	time.Sleep(20 * time.Millisecond)
	asStranger(t, func() {
		if err := d.Sweep(time.Millisecond); err == nil {
			t.Error("no error for files that stay")
		}
	})
	if left := temps(t, dir); !slices.Equal(left, names[:2]) {
		t.Errorf("left are %v", left)
	}
}
