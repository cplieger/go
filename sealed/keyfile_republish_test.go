package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/filesafe/filesafetest"
)

// writeLog records each write the writeFile seam passes to filesafe's
// root-relative writer, by name, with its bytes. While durable is false, a
// write answers Durable false once it reached the path.
type writeLog struct {
	names   []string
	data    [][]byte
	mu      sync.Mutex
	durable bool
}

func logWrites(t *testing.T) *writeLog {
	t.Helper()
	w := &writeLog{durable: true}
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.names = append(w.names, name)
		w.data = append(w.data, bytes.Clone(data))
		if err == nil && !w.durable {
			res.Durable = false
		}
		return res, err
	})
	return w
}

func (w *writeLog) setDurable(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.durable = on
}

// writes returns the bytes of each write to name the log saw.
func (w *writeLog) writes(name string) [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out [][]byte
	for i, n := range w.names {
		if n == name {
			out = append(out, w.data[i])
		}
	}
	return out
}

// renameFails makes the writeFile seam answer a rename error with EIO for
// each write of the key file at path, after the write took effect when
// took is true: POSIX rename(2) leaves the new name unaffected on a
// failure "for any reason other than [EIO]", and an NFS rename whose reply
// was lost has taken effect. The flag it returns turns it off.
func renameFails(t *testing.T, path string, took bool) *bool {
	t.Helper()
	on := true
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if !on || name != filepath.Base(path) {
			return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		}
		if took {
			if _, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...); err != nil {
				return filesafe.Result{}, err
			}
		}
		return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseRename, syscall.EIO)
	})
	return &on
}

// racedOnce makes the next open of the key file at path answer as
// filesafe's OpenRegularInRootNoFollow answers a name whose file changed
// between its Lstat and its open (its godoc): ErrRaced wrapping the open's
// ENOENT, which matches fs.ErrNotExist though a file was there before and
// after.
func racedOnce(t *testing.T, path string) {
	t.Helper()
	once := true
	stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
		if once && name == filepath.Base(path) {
			once = false
			return nil, nil, fmt.Errorf("%w: %w", filesafe.ErrRaced, openRefused(name, syscall.ENOENT))
		}
		return filesafe.OpenRegularInRootNoFollow(root, name)
	})
}

// checkEntries checks that dir holds exactly the names want.
func checkEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the key directory holds %q, want %q", got, want)
	}
}

// TestOpenRepublishes checks that OpenKeyFile writes the key file it found
// again before it hands out a key: no later sync can prove a rename whose
// own sync failed or never ran (fsync(2) reports a writeback error only to
// descriptors open when it was recorded), so every opener publishes the
// bytes it read as a new atomic write, renamed over the old name
// (rename(2)), and serves them only once filesafe reports that write
// durable. The file keeps its bytes and its mode, and only its lock file is
// beside it.
func TestOpenRepublishes(t *testing.T) {
	v := vectorIDs(t)
	text := keyFileText(t, "two keys")
	for _, mode := range []os.FileMode{0o600, 0o400} {
		t.Run(fmt.Sprintf("mode %#o", mode), func(t *testing.T) {
			dir := privateDir(t)
			path := writeKeyFile(t, dir, text, mode)
			before := statePath(t, path)
			w := logWrites(t)
			f := openKeyFile(t, path)
			if got, want := f.Sealer().KeyIDs(), (KeyIDs{Current: v["K2"], Previous: v["K1"]}); got != want {
				t.Errorf("KeyIDs = %+v, want %+v", got, want)
			}
			written := w.writes("sealing.key")
			if len(written) != 1 || string(written[0]) != text {
				t.Errorf("OpenKeyFile wrote the key file %d times, want once with the bytes it read", len(written))
			}
			fi, err := os.Lstat(path)
			if err != nil {
				t.Fatalf("Lstat: %v", err)
			}
			if before.id.Matches(fi) {
				t.Error("the key file is the file found, not a new one renamed over it")
			}
			if fi.Mode() != mode {
				t.Errorf("the key file's mode = %v, want %v kept", fi.Mode(), mode)
			}
			if got := statePath(t, path).data; got != text {
				t.Errorf("the key file holds %q, want its bytes kept", got)
			}
			checkEntries(t, dir, "sealing.key", "sealing.key.lock")
		})
	}
}

// TestOpenRepublishFails checks an open whose write of the key file it
// found fails: filesafe could not report it durable, its temporary file
// could not be made on a read-only filesystem (open(2) EROFS) or written
// (write(2) EIO), or its rename failed (rename(2) EIO, after which
// either file may be at the path). OpenKeyFile answers ErrNotDurable
// wrapping the cause, hands out no key and holds no lease, the path keeps
// the bytes it held, and the next open writes the file again.
func TestOpenRepublishFails(t *testing.T) {
	text := keyFileText(t, "one key")
	for _, tc := range []struct {
		name   string
		answer func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error)
		is     []error
	}{
		{"not durable", func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
			res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			res.Durable = false
			return res, err
		}, []error{ErrNotDurable}},
		{"a read-only filesystem", func(_ context.Context, _ *os.Root, name string, _ []byte, _ ...filesafe.WriteOption) (filesafe.Result, error) {
			return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseTempCreate, openRefused(name, syscall.EROFS))
		}, []error{ErrNotDurable, syscall.EROFS}},
		{"its write failing", func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
			return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseTempWrite, syscall.EIO)
		}, []error{ErrNotDurable, syscall.EIO}},
		{"its rename failing", func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
			return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseRename, syscall.EIO)
		}, []error{ErrNotDurable, syscall.EIO}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), text, 0o600)
			failing := true
			stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				if failing {
					return tc.answer(ctx, root, name, data, opts...)
				}
				return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			})
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, path, tc.is, []error{ErrKeyFileFormat, ErrUnsafeKeyFile, ErrKeyFileChanged})
			checkNoLease(t, path)
			if got := statePath(t, path).data; got != text {
				t.Errorf("the path holds %q, want the key file's bytes kept", got)
			}
			failing = false
			if got := openKeyFile(t, path).Sealer().KeyIDs(); got != (KeyIDs{Current: vectorIDs(t)["K1"]}) {
				t.Errorf("KeyIDs once the write works = %+v, want K1's", got)
			}
		})
	}
}

// moveKeyDirDuring makes the first write of the key file at path, in the
// key directory dir, publish through filesafe's root-relative writer and
// then move dir away to dir+".away" (rename(2) takes the directory and its
// entries along) and make a new one at dir, holding gen as its key file
// when gen is not empty.
func moveKeyDirDuring(t *testing.T, dir, path, gen string) {
	t.Helper()
	moved := false
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		if moved || name != filepath.Base(path) {
			return res, err
		}
		moved = true
		if rerr := os.Rename(dir, dir+".away"); rerr != nil {
			t.Errorf("move the key directory: %v", rerr)
		}
		if merr := os.Mkdir(dir, 0o700); merr != nil {
			t.Errorf("make a key directory in its place: %v", merr)
		}
		if gen != "" {
			if werr := os.WriteFile(path, []byte(gen), 0o600); werr != nil {
				t.Errorf("put the old generation at the path: %v", werr)
			}
		}
		return res, err
	})
}

// putKeyDirBack removes the directory a move left at dir and renames the
// moved one back.
func putKeyDirBack(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
}

// TestKeyDirMovedInPublication checks that no call serves or installs keys
// for a key directory the path left during its write: filesafe writes
// through the opened directory (os.Root), which rename(2) takes along. With
// the directory moved during the write and an old generation at the path,
// OpenKeyFile answers ErrKeyFileChanged naming the directory, with no key
// or lease; Create and rotate answer it, install nothing and keep the
// lease, and once the directory is back the retry installs its file.
func TestKeyDirMovedInPublication(t *testing.T) {
	keys := func(t *testing.T) (dir, path string) {
		dir = filepath.Join(privateDir(t), "keys")
		return dir, filepath.Join(dir, "sealing.key")
	}
	t.Run("OpenKeyFile", func(t *testing.T) {
		dir, path := keys(t)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		text := keyFileText(t, "one key")
		writeKeyFile(t, dir, text, 0o600)
		moveKeyDirDuring(t, dir, path, text)
		f, err := OpenKeyFile(t.Context(), path)
		checkRefusal(t, f, err, dir, []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile})
		checkNoLease(t, filepath.Join(dir+".away", "sealing.key"))
	})
	t.Run("Create", func(t *testing.T) {
		dir, path := keys(t)
		f := openKeyless(t, path)
		moveKeyDirDuring(t, dir, path, "")
		checkErr(t, f.Create(t.Context()), dir, []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile, ErrKeyExists})
		checkNoKey(t, f.Sealer())
		moved := filepath.Join(dir+".away", "sealing.key")
		checkLeaseHeld(t, moved)
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the path) = %v; want nothing written in the new directory", err)
		}
		written := lineIDs(readKeyLines(t, moved))
		putKeyDirBack(t, dir)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create with the directory back = %v, want nil", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	t.Run("rotate", func(t *testing.T) {
		dir, path := keys(t)
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		gen := statePath(t, path).data
		moveKeyDirDuring(t, dir, path, gen)
		checkErr(t, f.rotate(t.Context()), dir, []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile, errRotationPending})
		checkSeals(t, f.Sealer(), ids)
		if got := statePath(t, path).data; got != gen {
			t.Errorf("the path holds %q, want the old generation %q kept", got, gen)
		}
		moved := filepath.Join(dir+".away", "sealing.key")
		checkLeaseHeld(t, moved)
		written := lineIDs(readKeyLines(t, moved))
		putKeyDirBack(t, dir)
		if err := f.rotate(t.Context()); err != nil {
			t.Fatalf("rotate with the directory back = %v, want nil", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	// A key directory replaced during the write by a symlink to where it
	// moved or a regular file is refused for what is at its path, as
	// anywhere a key directory is checked (the ErrUnsafeKeyFile godoc), not
	// taken for another directory; the call keeps its write and installs it
	// once the directory is back.
	for _, tc := range []struct {
		name string
		put  func(dir string) error
		is   error
	}{
		{"a symlink to it", func(dir string) error { return os.Symlink(dir+".away", dir) }, filesafe.ErrSymlinkTarget},
		{"a regular file", func(dir string) error { return os.WriteFile(dir, nil, 0o600) }, filesafe.ErrNotDirectory},
	} {
		t.Run("rotate, the directory replaced by "+tc.name, func(t *testing.T) {
			dir, path := keys(t)
			f := createKeyFile(t, path)
			ids := f.Sealer().KeyIDs()
			moved := filepath.Join(dir+".away", "sealing.key")
			switched := false
			stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
				if switched || name != filepath.Base(path) {
					return res, err
				}
				switched = true
				if rerr := os.Rename(dir, dir+".away"); rerr != nil {
					t.Errorf("move the key directory: %v", rerr)
				}
				if perr := tc.put(dir); perr != nil {
					t.Errorf("put %s at the key directory's path: %v", tc.name, perr)
				}
				return res, err
			})
			checkErr(t, f.rotate(t.Context()), dir, []error{ErrUnsafeKeyFile, tc.is}, []error{ErrKeyFileChanged, errRotationPending})
			checkSeals(t, f.Sealer(), ids)
			checkLeaseHeld(t, moved)
			written := lineIDs(readKeyLines(t, moved))
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir+".away", dir); err != nil {
				t.Fatal(err)
			}
			if err := f.rotate(t.Context()); err != nil {
				t.Fatalf("rotate with the directory back = %v, want nil", err)
			}
			checkSeals(t, f.Sealer(), written)
		})
	}
}

// TestRenamedWithoutDirSync checks a key file renamed into place with no
// directory sync after it, by an earlier release or a holder that died
// first, and nothing else beside it: the rename alone is not durable
// (fsync(2): a file's directory entry needs an fsync of the directory), so
// the next OpenKeyFile writes the file again before it serves a key, and
// serves the renamed ring.
func TestRenamedWithoutDirSync(t *testing.T) {
	dir := privateDir(t)
	path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
	tmp := filepath.Join(dir, filesafe.TempName())
	tf, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tf.WriteString(keyFileText(t, "two keys")); err != nil {
		t.Fatal(err)
	}
	if err := tf.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := tf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	w := logWrites(t)
	v := vectorIDs(t)
	if got, want := openKeyFile(t, path).Sealer().KeyIDs(), (KeyIDs{Current: v["K2"], Previous: v["K1"]}); got != want {
		t.Errorf("KeyIDs = %+v, want the renamed ring's %+v", got, want)
	}
	if n := len(w.writes("sealing.key")); n != 1 {
		t.Errorf("OpenKeyFile wrote the key file %d times, want 1: the renamed file, again", n)
	}
	checkEntries(t, dir, "sealing.key", "sealing.key.lock")
}

// killedWriteChild names the helper mode of TestKilledBeforeDirSync.
const killedWriteChild = "SEALED_TEST_KILLED_WRITE"

// TestKilledBeforeDirSync checks a holder killed between its rename and its
// directory sync: this test binary, started again, rotates sealing.key
// through a writer that syncs its temporary file, renames it over the key
// file and SIGKILLs itself before the directory sync (signal(7): SIGKILL
// cannot be caught). Only the key file and its lock file are left. The next
// opener writes the renamed file again before it serves a key, answering
// ErrNotDurable with the cause while that write fails, and then serves the
// child's ring. On a full disk it serves that ring too, because the sync of
// a new change to the directory commits the rename before it.
func TestKilledBeforeDirSync(t *testing.T) {
	if os.Getenv(killedWriteChild) != "" {
		killedRotate(t)
		return
	}
	dir := privateDir(t)
	path := filepath.Join(dir, "sealing.key")
	a := createKeyFile(t, path)
	ids := a.Sealer().KeyIDs()
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestKilledBeforeDirSync$", "-test.count=1")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), killedWriteChild+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the child = %v, want it killed\n%s", err, out)
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the child = %v, want it killed by SIGKILL\n%s", err, out)
	}
	written := lineIDs(readKeyLines(t, path))
	if written.Previous != ids.Current {
		t.Fatalf("the path holds %+v, want the child's new key over %s\n%s", written, ids.Current, out)
	}
	checkEntries(t, dir, "sealing.key", "sealing.key.lock")
	failing, errno := true, syscall.EIO
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if failing {
			return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseTempWrite, errno)
		}
		return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
	})
	f, err := OpenKeyFile(t.Context(), path)
	checkRefusal(t, f, err, path, []error{ErrNotDurable, syscall.EIO}, nil)
	errno = syscall.ENOSPC
	full := openKeyFile(t, path)
	if got := full.Sealer().KeyIDs(); got != written {
		t.Errorf("KeyIDs on a full disk = %+v, want the written %+v", got, written)
	}
	if err := full.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	failing = false
	w := logWrites(t)
	if got := openKeyFile(t, path).Sealer().KeyIDs(); got != written {
		t.Errorf("KeyIDs after the child's death = %+v, want the written %+v", got, written)
	}
	if n := len(w.writes("sealing.key")); n != 1 {
		t.Errorf("OpenKeyFile wrote the key file %d times, want 1", n)
	}
}

// killedRotate is the helper's side, on sealing.key in its working
// directory.
func killedRotate(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	path := filepath.Join(wd, "sealing.key")
	f := openKeyFile(t, path)
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if name != filepath.Base(path) {
			return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		}
		tmp := filesafe.TempName()
		tf, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			t.Fatalf("create the temporary file: %v", err)
		}
		if _, err := tf.Write(data); err != nil {
			t.Fatalf("write the temporary file: %v", err)
		}
		if err := tf.Sync(); err != nil {
			t.Fatalf("sync the temporary file: %v", err)
		}
		if err := tf.Close(); err != nil {
			t.Fatalf("close the temporary file: %v", err)
		}
		if err := root.Rename(tmp, name); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL: %v", err)
		}
		select {}
	})
	err = f.rotate(t.Context())
	t.Errorf("rotate returned %v, want the process killed first", err)
}

// TestWaitingOpener is a guard: an OpenKeyFile that waits for the lease
// while its holder's rotate could not be reported durable writes the file
// it finds again, once, after the holder closes, and serves the written
// ring.
func TestWaitingOpener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		a := createKeyFile(t, path)
		w := logWrites(t)
		w.setDurable(false)
		if err := a.rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("rotate = %v, want ErrNotDurable", err)
		}
		written := lineIDs(readKeyLines(t, path))
		type opened struct {
			f   *KeyFile
			err error
		}
		done := make(chan opened, 1)
		go func() {
			f, err := OpenKeyFile(t.Context(), path)
			done <- opened{f, err}
		}()
		synctest.Wait()
		w.setDurable(true)
		before := len(w.writes("sealing.key"))
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		r := <-done
		if r.err != nil {
			t.Fatalf("the waiting OpenKeyFile: %v", r.err)
		}
		t.Cleanup(func() { _ = r.f.Close() })
		if got := r.f.Sealer().KeyIDs(); got != written {
			t.Errorf("the waiting OpenKeyFile's KeyIDs = %+v, want the written %+v", got, written)
		}
		if n := len(w.writes("sealing.key")) - before; n != 1 {
			t.Errorf("the waiting OpenKeyFile wrote the key file %d times, want 1", n)
		}
	})
}

// TestKeyFileSiblings checks that the key file's writes touch no other
// name in its directory, as age-keygen's -o writes only its output file:
// another app's key file at the key file's name with ".pending" added, and
// an unrelated file, are the same files with the same bytes
// (filesafe.Identify) after OpenKeyFile, Create, rotate and retire, each
// also retried after a write filesafe could not report durable, Close and
// a second open, and no temporary file is left.
func TestKeyFileSiblings(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "sealing.key")
	other := path + ".pending"
	if err := os.WriteFile(other, []byte(keyFileText(t, "two keys")), 0o600); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("not a key file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherBefore, notesBefore := statePath(t, other), statePath(t, notes)
	f := openKeyless(t, path)
	on := notDurable(t)
	for _, w := range []struct {
		name  string
		write func(context.Context) error
	}{{"Create", f.Create}, {"rotate", f.rotate}, {"retire", f.retire}} {
		*on = true
		if err := w.write(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("%s = %v, want ErrNotDurable", w.name, err)
		}
		*on = false
		if err := w.write(t.Context()); err != nil {
			t.Fatalf("%s retried: %v", w.name, err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	openKeyFile(t, path)
	checkUnchanged(t, other, otherBefore)
	checkUnchanged(t, notes, notesBefore)
	checkEntries(t, dir, "notes.txt", "sealing.key", "sealing.key.lock", "sealing.key.pending")
}

// TestAmbiguousRename checks a write whose rename failed with EIO, after
// which the path may hold either file (POSIX rename(2): the new name is
// left unaffected on any failure "other than [EIO]"): the call answers
// ErrNotDurable wrapping the EIO and keeps the lease. Its retry reads the
// path: the file it wrote is written again and installed, the file before
// it means the rename did not land and the retry runs afresh, and any
// other is ErrKeyFileChanged, from Create matching ErrKeyExists too, with
// nothing written.
func TestAmbiguousRename(t *testing.T) {
	for _, took := range []bool{true, false} {
		name := map[bool]string{true: "done", false: "not done"}[took]
		t.Run("Create retried over another key file, the rename "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			on := renameFails(t, path, took)
			checkErr(t, f.Create(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyExists})
			*on = false
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "two keys")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			before := statePath(t, path)
			checkErr(t, f.Create(t.Context()), path, []error{ErrKeyFileChanged, ErrKeyExists}, []error{ErrNotDurable})
			checkUnchanged(t, path, before)
			checkNoKey(t, f.Sealer())
			checkNoLease(t, path)
		})
		t.Run("rotate retried over another key file, the rename "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			ids := f.Sealer().KeyIDs()
			on := renameFails(t, path, took)
			checkErr(t, f.rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
			*on = false
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "two keys")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			before := statePath(t, path)
			for _, w := range []struct {
				name  string
				write func(context.Context) error
			}{{"retire", f.retire}, {"rotate", f.rotate}} {
				checkErr(t, w.write(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
			}
			checkUnchanged(t, path, before)
			checkSeals(t, f.Sealer(), ids)
		})
	}
	t.Run("Create, the rename done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := renameFails(t, path, true)
		checkErr(t, f.Create(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyExists})
		written := lineIDs(readKeyLines(t, path))
		checkNoKey(t, f.Sealer())
		checkInUse(t, path)
		*on = false
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create retried: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	t.Run("Create, the rename not done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := renameFails(t, path, false)
		checkErr(t, f.Create(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyExists})
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing at the path", err)
		}
		checkLeaseHeld(t, path)
		*on = false
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create retried: %v", err)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
	t.Run("rotate, the rename done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := renameFails(t, path, true)
		checkErr(t, f.rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
		written := lineIDs(readKeyLines(t, path))
		checkSeals(t, f.Sealer(), ids)
		*on = false
		if err := f.retire(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Errorf("retire over the uninstalled rotate = %v, want ErrNotDurable", err)
		}
		if err := f.rotate(t.Context()); err != nil {
			t.Fatalf("rotate retried: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	t.Run("rotate, the rename not done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := renameFails(t, path, false)
		checkErr(t, f.rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
		*on = false
		if err := f.rotate(t.Context()); err != nil {
			t.Fatalf("rotate retried over the installed file: %v", err)
		}
		if got := f.Sealer().KeyIDs(); got.Previous != ids.Current || got.Current == ids.Current {
			t.Errorf("KeyIDs after the retry = %+v, want a new current and previous %s", got, ids.Current)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
}

// TestRacedRead checks that ErrRaced, which also matches fs.ErrNotExist,
// shows neither a file nor its absence: from a read of the key file
// (OpenRegularInRootNoFollow's godoc: the name changed between its check
// and its open) or a lease wait (AcquireLease's: the lock file last found
// replaced). OpenKeyFile answers it with no key; a Create writes nothing
// over what is there; and a retry after ErrNotDurable answers it, keeps
// the lease and later installs the file it wrote.
func TestRacedRead(t *testing.T) {
	t.Run("OpenKeyFile", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
		racedOnce(t, path)
		f, err := OpenKeyFile(t.Context(), path)
		checkRefusal(t, f, err, path, []error{filesafe.ErrRaced}, []error{ErrKeyFileFormat})
		checkNoLease(t, path)
	})
	t.Run("OpenKeyFile with a raced lease", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
		stubAcquireLease(t, func(_ context.Context, lockPath string) (*filesafe.Lease, error) {
			if err := os.Remove(path); err != nil {
				t.Errorf("remove the key file: %v", err)
			}
			raced := fmt.Errorf("%w: %s: %w", filesafe.ErrRaced, lockPath, &fs.PathError{Op: "open", Path: lockPath, Err: syscall.ENOENT})
			return nil, fmt.Errorf("%w: %w", raced, context.DeadlineExceeded)
		})
		f, err := OpenKeyFile(t.Context(), path)
		checkRefusal(t, f, err, path+lockSuffix, []error{filesafe.ErrRaced}, []error{ErrKeyFileChanged, ErrKeyFileInUse})
	})
	t.Run("Create", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		writeKeyFile(t, filepath.Dir(path), keyFileText(t, "one key"), 0o600)
		before := statePath(t, path)
		racedOnce(t, path)
		checkErr(t, f.Create(t.Context()), path, []error{filesafe.ErrRaced}, nil)
		checkUnchanged(t, path, before)
		checkNoKey(t, f.Sealer())
		checkNoLease(t, path)
	})
	t.Run("Create retried", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		written := lineIDs(readKeyLines(t, path))
		before := statePath(t, path)
		racedOnce(t, path)
		checkErr(t, f.Create(t.Context()), path, []error{filesafe.ErrRaced}, []error{ErrKeyExists})
		checkUnchanged(t, path, before)
		checkInUse(t, path)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create once the read is healthy: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	t.Run("retire and rotate after rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := notDurable(t)
		if err := f.rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		written := lineIDs(readKeyLines(t, path))
		before := statePath(t, path)
		for _, w := range []struct {
			name  string
			write func(context.Context) error
		}{{"retire", f.retire}, {"rotate", f.rotate}} {
			racedOnce(t, path)
			checkErr(t, w.write(t.Context()), path, []error{filesafe.ErrRaced}, []error{ErrKeyFileChanged})
		}
		checkUnchanged(t, path, before)
		checkSeals(t, f.Sealer(), ids)
		checkInUse(t, path)
		if err := f.rotate(t.Context()); err != nil {
			t.Fatalf("rotate once the read is healthy: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
}

// TestWriteIdentity checks how a KeyFile tells its own files from others:
// by the keys and, once known, the inode (stat(2) st_ino). With the Lstat
// after its write failed (lstat(2) EIO) the inode is unknown, so a retry
// whose read cannot tell, for a done context or a mode refusal, answers
// that error, keeps the lease and later installs the write. The same keys
// on another inode than a known write or the installed file are another
// file: ErrKeyFileChanged, from Create with ErrKeyExists, lease given up.
func TestWriteIdentity(t *testing.T) {
	unknown := func(t *testing.T, path string) (*KeyFile, KeyIDs) {
		t.Helper()
		f := openKeyless(t, path)
		on, armed := true, false
		stubLstatInRoot(t, func(root *os.Root, name string) (fs.FileInfo, error) {
			if armed {
				armed = false
				return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.EIO}
			}
			return root.Lstat(name)
		})
		stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
			res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			if on && err == nil && name == filepath.Base(path) {
				res.Durable, armed = false, true
			}
			return res, err
		})
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		on = false
		return f, lineIDs(readKeyLines(t, path))
	}
	t.Run("unknown, a done context", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, written := unknown(t, path)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		checkErr(t, f.Create(ctx), path, []error{context.Canceled}, []error{ErrKeyExists})
		checkInUse(t, path)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create with a live context: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	// Its own write widened to 0700 is still its write: its mode is no
	// refusal, so the retry installs it, written again at that mode.
	t.Run("unknown, its mode widened", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, written := unknown(t, path)
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create over its own write at 0700: %v", err)
		}
		checkSeals(t, f.Sealer(), written)
		checkMode(t, path, 0o700)
	})
	// copyOnto renames a copy of the file at path, at 0600, over it.
	copyOnto := func(t *testing.T, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := filesafe.WriteFile(t.Context(), path, data, filesafe.WithMode(0o600)); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	t.Run("a copy of its write on another inode", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		copyOnto(t, path)
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), path, []error{ErrKeyFileChanged, ErrKeyExists}, []error{ErrNotDurable})
		checkUnchanged(t, path, before)
		checkNoKey(t, f.Sealer())
		checkNoLease(t, path)
	})
	t.Run("retire and rotate over a copy of the installed file", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		copyOnto(t, path)
		before := statePath(t, path)
		for _, w := range []struct {
			name  string
			write func(context.Context) error
		}{{"retire", f.retire}, {"rotate", f.rotate}} {
			checkErr(t, w.write(t.Context()), path, []error{ErrKeyFileChanged}, nil)
		}
		checkUnchanged(t, path, before)
		checkSeals(t, f.Sealer(), ids)
	})
}

// TestPreRenameFailure is a guard: a call with no uninstalled write whose
// write fails before its rename (filesafe's WriteError: the data did not
// reach the final path) answers that error, write(2)'s ENOSPC here, never
// ErrNotDurable, leaves the path as it was, and the next call runs afresh.
func TestPreRenameFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, path string) *KeyFile
		write func(*KeyFile, context.Context) error
	}{
		{"Create", func(t *testing.T, path string) *KeyFile { return openKeyless(t, path) }, (*KeyFile).Create},
		{"rotate", func(t *testing.T, path string) *KeyFile { return createKeyFile(t, path) }, (*KeyFile).rotate},
		{"retire", func(t *testing.T, path string) *KeyFile {
			f := createKeyFile(t, path)
			if err := f.rotate(t.Context()); err != nil {
				t.Fatalf("rotate: %v", err)
			}
			return f
		}, (*KeyFile).retire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := tc.start(t, path)
			ids := f.Sealer().KeyIDs()
			before := statePath(t, path)
			failing := true
			stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				if failing {
					return filesafe.Result{}, filesafetest.WriteError(filesafe.PhaseTempWrite, syscall.ENOSPC)
				}
				return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			})
			checkErr(t, tc.write(f, t.Context()), path, []error{syscall.ENOSPC}, []error{ErrNotDurable, ErrKeyExists, ErrKeyFileChanged})
			checkUnchanged(t, path, before)
			if got := f.Sealer().KeyIDs(); got != ids {
				t.Errorf("KeyIDs = %+v, want %+v kept", got, ids)
			}
			failing = false
			if err := tc.write(f, t.Context()); err != nil {
				t.Fatalf("%s once the write works: %v", tc.name, err)
			}
		})
	}
}

// TestLongKeyName checks a key file name of 250 bytes, the longest earlier
// releases worked with: its lock file's name, with ".lock" added, is 255
// bytes, NAME_MAX on Linux and macOS (limits.h; open(2) ENAMETOOLONG past
// it). Create, rotate, retire and OpenKeyFile work there, so no name the
// module or filesafe's writer makes beside the key file is longer than the
// lock file's.
func TestLongKeyName(t *testing.T) {
	path := filepath.Join(privateDir(t), strings.Repeat("k", 250))
	f := createKeyFile(t, path)
	for _, w := range []struct {
		name  string
		write func(context.Context) error
	}{{"rotate", f.rotate}, {"retire", f.retire}} {
		if err := w.write(t.Context()); err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
	}
	ids := f.Sealer().KeyIDs()
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := openKeyFile(t, path).Sealer().KeyIDs(); got != ids {
		t.Errorf("KeyIDs after a reopen = %+v, want %+v", got, ids)
	}
}
