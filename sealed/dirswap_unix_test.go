//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/filesafe"
)

func swapDir(t *testing.T, dir string, mode os.FileMode, text string) {
	t.Helper()
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatalf("move the directory away: %v", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make another in its place: %v", err)
	}
	if text != "" {
		writeKeyFile(t, dir, text, 0o600)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatalf("chmod the new directory: %v", err)
	}
}

// fifoAt puts a FIFO at dir in place of the directory there and returns a
// function that reports whether a reader waited in open(2) on it. Until that
// is called, at the latest when the test ends, a writer tries to open the
// FIFO without blocking, which succeeds only while a reader waits there
// (fifo(7): ENXIO otherwise), and so also lets that reader go on.
func fifoAt(t *testing.T, dir string) (readerWaited func() bool) {
	t.Helper()
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatalf("move the directory away: %v", err)
	}
	if err := mkfifo(dir); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	stop := make(chan struct{})
	came := make(chan bool, 1)
	go func() {
		for {
			select {
			case <-stop:
				came <- false
				return
			default:
			}
			if f, err := os.OpenFile(dir, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil { // #nosec G304 -- the test's own FIFO
				_ = f.Close()
				came <- true
				return
			}
			runtime.Gosched()
		}
	}()
	readerWaited = sync.OnceValue(func() bool {
		close(stop)
		return <-came
	})
	t.Cleanup(func() { readerWaited() })
	return readerWaited
}

func keyDirLines(h *logRecorder) []string {
	var out []string
	for _, l := range h.sealedLines() {
		if strings.Contains(l, " file=key_dir ") {
			out = append(out, l)
		}
	}
	return out
}

func fsDirLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "WARN filesafe: private directory ") {
			out = append(out, l)
		}
	}
	return out
}

var opens = []struct {
	name string
	open func(ctx context.Context, path string, opts ...KeyFileOption) error
}{
	{"OpenKeyFile", func(ctx context.Context, path string, opts ...KeyFileOption) error {
		f, err := OpenKeyFile(ctx, path, opts...)
		if err == nil {
			err = f.Close()
		}
		return err
	}},
	{"OpenKeyFileReadOnly", func(ctx context.Context, path string, opts ...KeyFileOption) error {
		_, err := OpenKeyFileReadOnly(ctx, path, opts...)
		return err
	}},
}

// TestKeyDirLineDescribesTheDirectoryOpened checks that an open's one
// key_dir line reports the directory it opened and goes on with: a key
// directory at 0700 replaced by one at 0750 right after the check of its
// name is logged with the reach of the one at 0750.
func TestKeyDirLineDescribesTheDirectoryOpened(t *testing.T) {
	text := keyFileText(t, "one key")
	for _, o := range opens {
		t.Run(o.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, text, 0o600)
			checked := dirReach(t, dir)
			swapped := false
			stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
				reach, err := filesafe.CheckDataDir(d)
				if d == dir && !swapped {
					swapped = true
					swapDir(t, dir, 0o750, text)
				}
				return reach, err
			})
			rec, opt := newRecorder()
			if err := o.open(t.Context(), path, opt); err != nil {
				t.Fatalf("%s: %v; want it opened", o.name, err)
			}
			opened := dirReach(t, dir)
			if !swapped || sameReach(checked, opened) {
				t.Fatalf("fixture invalid: swapped %v, the two directories' reach %v and %v", swapped, checked, opened)
			}
			if got, want := keyDirLines(rec), []string{reachLine("key_dir", opened)}; !slices.Equal(got, want) {
				t.Errorf("key_dir lines\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// TestCreateLogsTheKeyDirItOpens checks that the one filesafe line about
// the key directory Create makes describes the directory it opens and
// writes in: one made at 0700, replaced by one at 0750 between the make and
// the open, is reported at 0750's reach, and sealed adds no line.
func TestCreateLogsTheKeyDirItOpens(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	path := filepath.Join(dir, "sealing.key")
	rec, opt := newRecorder()
	f := openKeyless(t, path, opt)
	var made *filesafe.Reach
	stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
		res, err := filesafe.EnsurePrivateDir(d, opts...)
		if err == nil && d == dir {
			made = res.Reach
			swapDir(t, dir, 0o750, "")
		}
		return res, err
	})
	if err := f.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	opened := dirReach(t, dir)
	if sameReach(made, opened) {
		t.Fatalf("fixture invalid: both directories' reach is %v", opened)
	}
	if got := fsDirLines(rec.got()); len(got) != 1 || !strings.HasSuffix(got[0], " reach="+opened.String()) {
		t.Errorf("filesafe directory lines %q, want one with reach %q", got, opened.String())
	}
	if got := rec.sealedLines(); len(got) != 0 {
		t.Errorf("sealed lines %q, want none", got)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the key file is not in the directory Create opened: %v", err)
	}
}

// TestCreateLogsTheKeyDirWhenTheLeaseFails checks that a Create whose lease
// fails, as where the app's user cannot make the lock file, still reports
// the key directory it opened, as it is once the lease failed: a directory
// made at 0700 and widened to 0755 during the lease's try.
func TestCreateLogsTheKeyDirWhenTheLeaseFails(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	rec, opt := newRecorder()
	f := openKeyless(t, filepath.Join(dir, "sealing.key"), opt)
	var made *filesafe.Reach
	stubAcquireLease(t, func(context.Context, string) (*filesafe.Lease, error) {
		made = dirReach(t, dir)
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Error(err)
		}
		return nil, syscall.EACCES
	})
	if err := f.Create(t.Context()); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("Create = %v, want the lease's EACCES", err)
	}
	want := dirReach(t, dir)
	if want == nil || sameReach(made, want) {
		t.Fatalf("fixture invalid: the reach at 0700 %v and at 0755 %v", made, want)
	}
	if got := fsDirLines(rec.got()); len(got) != 1 || !strings.HasSuffix(got[0], " reach="+want.String()) {
		t.Errorf("filesafe directory lines %q, want one with reach %q", got, want.String())
	}
}

// TestCreateLogsTheKeyDirAfterTheLeaseWait checks that Create reports the
// key directory as it is once the lease is held: a directory widened to
// 0755 while Create waits for the lease is reported at 0755's reach.
func TestCreateLogsTheKeyDirAfterTheLeaseWait(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	rec, opt := newRecorder()
	f := openKeyless(t, filepath.Join(dir, "sealing.key"), opt)
	stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Error(err)
		}
		return filesafe.AcquireLease(ctx, lockPath)
	})
	if err := f.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	want := dirReach(t, dir)
	if want == nil {
		t.Fatal("fixture invalid: filesafe shows no reach for a directory at 0755")
	}
	if got := fsDirLines(rec.got()); len(got) != 1 || !strings.HasSuffix(got[0], " reach="+want.String()) {
		t.Errorf("filesafe directory lines %q, want one with reach %q", got, want.String())
	}
}

// TestCreateLogsTheKeyDirMovedDuringTheLease checks that a Create whose
// key directory is moved away once it holds the lease, so its recheck
// answers ErrKeyFileChanged, still reports the directory it opened.
func TestCreateLogsTheKeyDirMovedDuringTheLease(t *testing.T) {
	dir := filepath.Join(privateDir(t), "keys")
	rec, opt := newRecorder()
	f := openKeyless(t, filepath.Join(dir, "sealing.key"), opt)
	stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
		l, err := filesafe.AcquireLease(ctx, lockPath)
		if cerr := os.Chmod(dir, 0o755); cerr != nil {
			t.Error(cerr)
		}
		if rerr := os.Rename(dir, dir+".moved"); rerr != nil {
			t.Error(rerr)
		}
		return l, err
	})
	if err := f.Create(t.Context()); !errors.Is(err, ErrKeyFileChanged) {
		t.Fatalf("Create = %v, want ErrKeyFileChanged", err)
	}
	want := dirReach(t, dir+".moved")
	if want == nil {
		t.Fatal("fixture invalid: filesafe shows no reach for a directory at 0755")
	}
	if got := fsDirLines(rec.got()); len(got) != 1 || !strings.HasSuffix(got[0], " reach="+want.String()) {
		t.Errorf("filesafe directory lines %q, want one with reach %q", got, want.String())
	}
}

// TestRotationDirLogsTheOneOpened is TestCreateLogsTheKeyDirItOpens for a
// rotation directory the run makes.
func TestRotationDirLogsTheOneOpened(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	rec, opt := newRecorder()
	f := createKeyFile(t, path, opt)
	rot := path + rotationSuffix
	var made *filesafe.Reach
	stubEnsurePrivateDirInRoot(t, func(root *os.Root, name string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
		res, err := filesafe.EnsurePrivateDirInRoot(root, name, opts...)
		if err == nil && name == filepath.Base(rot) {
			made = res.Reach
			swapDir(t, rot, 0o750, "")
		}
		return res, err
	})
	before := len(rec.got())
	openRotation(t, f)
	opened := dirReach(t, rot)
	if sameReach(made, opened) {
		t.Fatalf("fixture invalid: both directories' reach is %v", opened)
	}
	if got := fsDirLines(rec.got()[before:]); len(got) != 1 || !strings.HasSuffix(got[0], " reach="+opened.String()) {
		t.Errorf("filesafe directory lines %q, want one with reach %q", got, opened.String())
	}
	if got := rec.sealedLines(); len(got) != 0 {
		t.Errorf("sealed lines %q, want none", got)
	}
}

// TestFIFOAtADirectoryNeverWaits checks that a FIFO put at the key or the
// rotation directory's name after its check is refused at once, as not a
// directory, without an open that waits on it for a writer, which could
// wait for good.
func TestFIFOAtADirectoryNeverWaits(t *testing.T) {
	text := keyFileText(t, "one key")
	for _, o := range opens {
		t.Run(o.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, text, 0o600)
			var readerWaited func() bool
			stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
				reach, err := filesafe.CheckDataDir(d)
				if d == dir && readerWaited == nil {
					readerWaited = fifoAt(t, dir)
				}
				return reach, err
			})
			err := o.open(t.Context(), path)
			if readerWaited == nil {
				t.Fatal("fixture invalid: no FIFO was put at the key directory")
			}
			if readerWaited() {
				t.Error("the open waited on the FIFO for a writer")
			}
			checkErr(t, err, dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, nil)
		})
	}
	t.Run("Create", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		f := openKeyless(t, filepath.Join(dir, "sealing.key"))
		var readerWaited func() bool
		stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			res, err := filesafe.EnsurePrivateDir(d, opts...)
			if err == nil && d == dir {
				readerWaited = fifoAt(t, dir)
			}
			return res, err
		})
		err := f.Create(t.Context())
		if readerWaited == nil {
			t.Fatal("fixture invalid: no FIFO was put at the key directory")
		}
		if readerWaited() {
			t.Error("Create waited on the FIFO for a writer")
		}
		checkErr(t, err, dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, nil)
	})
	t.Run("rotation directory", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		rot := path + rotationSuffix
		if err := os.Mkdir(rot, 0o700); err != nil {
			t.Fatal(err)
		}
		var readerWaited func() bool
		stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
			reach, err := filesafe.CheckDataDirInRoot(root, name)
			if name == filepath.Base(rot) && readerWaited == nil {
				readerWaited = fifoAt(t, rot)
			}
			return reach, err
		})
		d, err := f.openRotationDir(false)
		if d != nil {
			d.Close()
		}
		if readerWaited == nil {
			t.Fatal("fixture invalid: no FIFO was put at the rotation directory")
		}
		if readerWaited() {
			t.Error("openRotationDir waited on the FIFO for a writer")
		}
		checkErr(t, err, rot, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, nil)
	})
}

// TestFileAtTheKeyDirIsRefused checks that a file put at the key
// directory's name after its check is refused as not a directory even when
// the name changes again right after the refusal's check: the open's
// ENOTDIR never reads as a missing directory, so an open is not keyless
// where an empty directory is back, nor Create ErrKeyFileChanged where
// nothing is.
func TestFileAtTheKeyDirIsRefused(t *testing.T) {
	text := keyFileText(t, "one key")
	putFile := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Rename(dir, dir+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// stubPutBack has dir's check number calls+1 remove the file it finds,
	// making an empty directory there where remake is set.
	stubPutBack := func(t *testing.T, dir string, calls int, remake bool) {
		n := 0
		stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
			reach, err := filesafe.CheckDataDir(d)
			if d != dir {
				return reach, err
			}
			n++
			switch n {
			case calls:
				putFile(t, dir)
			case calls + 1:
				if rerr := os.Remove(dir); rerr != nil {
					t.Error(rerr)
				}
				if remake {
					if merr := os.Mkdir(dir, 0o700); merr != nil {
						t.Error(merr)
					}
				}
			}
			return reach, err
		})
	}
	for _, o := range opens {
		t.Run(o.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, text, 0o600)
			stubPutBack(t, dir, 1, true)
			checkErr(t, o.open(t.Context(), path), dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, nil)
		})
	}
	t.Run("Create", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		f := openKeyless(t, filepath.Join(dir, "sealing.key"))
		stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			res, err := filesafe.EnsurePrivateDir(d, opts...)
			if err == nil && d == dir {
				putFile(t, dir)
			}
			return res, err
		})
		stubPutBack(t, dir, 0, false)
		checkErr(t, f.Create(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, nil)
	})
}
