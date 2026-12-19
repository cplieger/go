//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// openFunc opens the key file at path and answers only the error, closing
// what it opened.
type openFunc func(ctx context.Context, path string) error

// bothOpens runs check once with OpenKeyFile and once with
// OpenKeyFileReadOnly, each on the fixture check builds, and checks that
// both refuse in one message: the read-only open refuses each case
// OpenKeyFile does, in the same words.
func bothOpens(t *testing.T, check func(t *testing.T, open openFunc)) {
	t.Helper()
	var msgs [2]string
	arms := [2]struct {
		name string
		open openFunc
	}{
		{"OpenKeyFile", func(ctx context.Context, path string) error {
			f, err := OpenKeyFile(ctx, path)
			if f != nil {
				_ = f.Close()
			}
			return err
		}},
		{"OpenKeyFileReadOnly", func(ctx context.Context, path string) error {
			o, err := OpenKeyFileReadOnly(ctx, path)
			if o != nil && err != nil {
				t.Errorf("OpenKeyFileReadOnly = an Opener, %v; want none", err)
			}
			return err
		}},
	}
	for i, arm := range arms {
		t.Run(arm.name, func(t *testing.T) {
			check(t, func(ctx context.Context, path string) error {
				err := arm.open(ctx, path)
				if err != nil {
					msgs[i] = err.Error()
				}
				return err
			})
		})
	}
	if msgs[0] != msgs[1] {
		t.Errorf("OpenKeyFile answers %q, OpenKeyFileReadOnly %q", msgs[0], msgs[1])
	}
}

// openReadOnly opens path read-only, failing the test on an error.
func openReadOnly(t *testing.T, path string) *Opener {
	t.Helper()
	o, err := OpenKeyFileReadOnly(t.Context(), path)
	if err != nil {
		t.Fatalf("OpenKeyFileReadOnly: %v", err)
	}
	return o
}

// readerChild names the helper mode of TestReadOnlyBesideWriter; it holds
// the key file's path, and readerValues the two values to open.
const (
	readerChild  = "SEALED_TEST_READER"
	readerValues = "SEALED_TEST_READER_VALUES"
)

const readerPurpose Purpose = "example/reader"

// TestReadOnlyBesideWriter runs the read-only open in a second process,
// this test binary started again, while this process's KeyFile holds the
// lease (flock(2) excludes another process's exclusive lock, never a
// reader that takes none): the child opens a value sealed before a
// rotation, with current false, and one sealed after, with current true.
// The writer keeps its lease and its keys.
func TestReadOnlyBesideWriter(t *testing.T) {
	if path := os.Getenv(readerChild); path != "" {
		o := openReadOnly(t, path)
		for value := range strings.SplitSeq(os.Getenv(readerValues), " ") {
			p, cur, err := o.OpenAtRest(readerPurpose, value)
			if err != nil {
				t.Fatalf("OpenAtRest: %v", err)
			}
			fmt.Printf("opened %s %v\n", p, cur)
		}
		return
	}
	dir := privateDir(t)
	path := filepath.Join(dir, "sealing.key")
	f := createKeyFile(t, path)
	s := f.Sealer()
	before, err := s.SealAtRest(readerPurpose, []byte("before"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	if err := f.rotate(t.Context()); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	after, err := s.SealAtRest(readerPurpose, []byte("after"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReadOnlyBesideWriter$", "-test.count=1")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), readerChild+"="+path, readerValues+"="+before+" "+after)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the reader = %v\n%s", err, out)
	}
	if want := "opened before false\nopened after true\n"; !strings.Contains(string(out), want) {
		t.Errorf("the reader printed\n%s\nwant %q", out, want)
	}
	if _, err := filesafe.TryLease(path + lockSuffix); !errors.Is(err, filesafe.ErrLeaseHeld) {
		t.Errorf("TryLease = %v; want the writer's lease still held", err)
	}
	if p, _, err := s.OpenAtRest(readerPurpose, before); err != nil || string(p) != "before" {
		t.Errorf("the writer's OpenAtRest = %q, %v", p, err)
	}
}

// TestReadOnlyKeys checks that an Opener opens the vectors' values, sealed
// under K1, the previous key of the two-key file, with current false, and
// a value under K2, the current key, with current true, as the KeyFile's
// Sealer does; a value under a key the file does not hold is ErrInvalid.
// It keeps the keys it read once the file's keys change.
func TestReadOnlyKeys(t *testing.T) {
	v := loadVectors(t)
	purpose := Purpose(v.Values.Purpose)
	path := writeKeyFile(t, privateDir(t), keyFileText(t, "two keys"), 0o600)
	o := openReadOnly(t, path)
	if p, cur, err := o.Open(purpose, v.Values.Expiring); err != nil || cur || string(p) != v.Values.Payload {
		t.Errorf("Open(the vectors' value) = %q, %v, %v; want %q, false, nil", p, cur, err, v.Values.Payload)
	}
	if p, cur, err := o.OpenAtRest(purpose, v.Values.AtRest); err != nil || cur || string(p) != v.Values.Payload {
		t.Errorf("OpenAtRest(the vectors' value) = %q, %v, %v; want %q, false, nil", p, cur, err, v.Values.Payload)
	}
	for _, tc := range []struct {
		name string
		key  [keyLen]byte
		cur  bool
		err  error
	}{
		{"current key", v.key(t, "K2"), true, nil},
		{"previous key", v.key(t, "K1"), false, nil},
		{"another key", k3, false, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(tc.key)
			value, err := s.Seal(purpose, []byte("x"), time.Hour)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if _, cur, err := o.Open(purpose, value); cur != tc.cur || !errors.Is(err, tc.err) {
				t.Errorf("Open = %v, %v; want %v, %v", cur, err, tc.cur, tc.err)
			}
			atRest, err := s.SealAtRest(purpose, []byte("x"))
			if err != nil {
				t.Fatalf("SealAtRest: %v", err)
			}
			if _, cur, err := o.OpenAtRest(purpose, atRest); cur != tc.cur || !errors.Is(err, tc.err) {
				t.Errorf("OpenAtRest = %v, %v; want %v, %v", cur, err, tc.cur, tc.err)
			}
		})
	}
	t.Run("keys kept", func(t *testing.T) {
		f := openKeyFile(t, path)
		if err := f.retire(t.Context()); err != nil {
			t.Fatalf("retire: %v", err)
		}
		if _, cur, err := o.OpenAtRest(purpose, v.Values.AtRest); err != nil || cur {
			t.Errorf("OpenAtRest after the retire = %v, %v; want the previous key still held", cur, err)
		}
		if got, want := openReadOnly(t, path).s.KeyIDs(), f.Sealer().KeyIDs(); got != want {
			t.Errorf("a new Opener holds %+v, want the file's %+v", got, want)
		}
	})
}

// TestReadOnlyNoKey checks ErrNoKey, alone, where no key file is: no
// directory, an empty directory, and a file removed before its read, with
// nothing made in the directory; and that the zero and nil Opener answer
// ErrNoKey from both calls.
func TestReadOnlyNoKey(t *testing.T) {
	check := func(t *testing.T, path string) {
		t.Helper()
		o, err := OpenKeyFileReadOnly(t.Context(), path)
		if _, isErr := errors.AsType[*Error](err); o != nil || !errors.Is(err, ErrNoKey) || isErr {
			t.Errorf("OpenKeyFileReadOnly = an Opener %v, %v; want none, ErrNoKey alone", o != nil, err)
		}
	}
	t.Run("no directory", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		check(t, filepath.Join(dir, "sealing.key"))
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the directory) = %v; want none made", err)
		}
	})
	t.Run("no key file", func(t *testing.T) {
		dir := privateDir(t)
		check(t, filepath.Join(dir, "sealing.key"))
		checkEntries(t, dir)
	})
	t.Run("key file gone by the read", func(t *testing.T) {
		dir := privateDir(t)
		path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
		stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("remove the key file: %v", err)
			}
			return filesafe.CheckDataDir(d)
		})
		check(t, path)
		checkEntries(t, dir)
	})
	t.Run("zero and nil Opener", func(t *testing.T) {
		s := New(k1)
		value, err := s.Seal("example/nokey", []byte("x"), time.Hour)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		atRest, err := s.SealAtRest("example/nokey", []byte("x"))
		if err != nil {
			t.Fatalf("SealAtRest: %v", err)
		}
		for _, o := range []*Opener{nil, {}} {
			if p, cur, err := o.Open("example/nokey", value); p != nil || cur || !errors.Is(err, ErrNoKey) {
				t.Errorf("Open = %q, %v, %v; want ErrNoKey", p, cur, err)
			}
			if p, cur, err := o.OpenAtRest("example/nokey", atRest); p != nil || cur || !errors.Is(err, ErrNoKey) {
				t.Errorf("OpenAtRest = %q, %v, %v; want ErrNoKey", p, cur, err)
			}
		}
	})
}

// dirState is what Lstat shows of each entry of a directory, and of the
// directory itself under ".".
func dirState(t *testing.T, dir string) map[string]fs.FileInfo {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	st := map[string]fs.FileInfo{}
	for _, name := range append([]string{"."}, namesOf(entries)...) {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		st[name] = fi
	}
	return st
}

func namesOf(entries []fs.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// checkDirState checks that dir holds the entries before held, each the
// same file with the same mode, size and mtime.
func checkDirState(t *testing.T, dir string, before map[string]fs.FileInfo) {
	t.Helper()
	after := dirState(t, dir)
	for name, fi := range after {
		was, ok := before[name]
		switch {
		case !ok:
			t.Errorf("%s was made", name)
		case !os.SameFile(was, fi) || was.Mode() != fi.Mode() || was.Size() != fi.Size() || !was.ModTime().Equal(fi.ModTime()):
			t.Errorf("%s changed: %v %d %v, was %v %d %v", name, fi.Mode(), fi.Size(), fi.ModTime(), was.Mode(), was.Size(), was.ModTime())
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			t.Errorf("%s was removed", name)
		}
	}
}

// TestReadOnlyWritesNothing checks that the read-only open takes no lease
// and writes or makes nothing: the key directory's listing, each entry's
// inode, mode, size and mtime and the directory's own are as they were,
// beside a writer holding the file, after one closed it, and where no lock
// file is, which stays missing. No seam that writes or leases is called.
func TestReadOnlyWritesNothing(t *testing.T) {
	text := keyFileText(t, "two keys")
	for _, tc := range []struct {
		name string
		make func(t *testing.T, dir string) string
	}{
		{"beside a writer", func(t *testing.T, dir string) string {
			path := writeKeyFile(t, dir, text, 0o600)
			openKeyFile(t, path)
			return path
		}},
		{"after a writer", func(t *testing.T, dir string) string {
			path := writeKeyFile(t, dir, text, 0o600)
			if err := openKeyFile(t, path).Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			return path
		}},
		{"no lock file", func(t *testing.T, dir string) string { return writeKeyFile(t, dir, text, 0o400) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := privateDir(t)
			path := tc.make(t, dir)
			stubAcquireLease(t, func(context.Context, string) (*filesafe.Lease, error) {
				t.Error("the read-only open took a lease")
				return nil, errors.ErrUnsupported
			})
			stubWriteFile(t, func(context.Context, *os.Root, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
				t.Error("the read-only open wrote a file")
				return filesafe.Result{}, errors.ErrUnsupported
			})
			stubEnsurePrivateDir(t, func(string, ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
				t.Error("the read-only open made a directory")
				return filesafe.PrivateDirResult{}, errors.ErrUnsupported
			})
			before := dirState(t, dir)
			// A coarse mtime clock could hide a write within its tick.
			time.Sleep(20 * time.Millisecond)
			if got, want := openReadOnly(t, path).s.KeyIDs(), lineIDs(readKeyLines(t, path)); got != want {
				t.Errorf("KeyIDs = %+v, want the file's %+v", got, want)
			}
			checkDirState(t, dir, before)
		})
	}
}

// TestReadOnlyDuringRotation reads the key file read-only while a KeyFile
// rotates and retires it: filesafe renames each new file into place
// (rename(2): the name refers to the old file or the new one, never
// neither), so every read finds a whole file, never a short one or none,
// holding keys the writer wrote.
func TestReadOnlyDuringRotation(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	written := map[KeyIDs]bool{f.Sealer().KeyIDs(): true}
	var seen []KeyIDs
	var done atomic.Bool
	var wg sync.WaitGroup
	stop := func() { done.Store(true); wg.Wait() }
	defer stop()
	wg.Go(func() {
		for !done.Load() {
			o, err := OpenKeyFileReadOnly(t.Context(), path)
			if err != nil {
				t.Errorf("OpenKeyFileReadOnly during the rotation: %v", err)
				return
			}
			seen = append(seen, o.s.KeyIDs())
		}
	})
	for range 20 {
		for _, step := range []func(context.Context) error{f.rotate, f.retire} {
			if err := step(t.Context()); err != nil {
				t.Fatalf("rotate or retire: %v", err)
			}
			written[f.Sealer().KeyIDs()] = true
		}
	}
	stop()
	if len(seen) == 0 {
		t.Fatal("no read ran during the rotation")
	}
	for _, ids := range seen {
		if !written[ids] {
			t.Errorf("a read found %+v, which the writer never held", ids)
		}
	}
}

// TestReadOnlyLockFile checks the lock-file refusals the shared tables
// cannot make unprivileged: another user's lock file, seen through the
// geteuid seam, is ErrUnsafeKeyFile with filesafe.ErrNotOwned naming the
// lock file before the key file is read; and a lock file whose Lstat is
// refused (lstat(2) EACCES) in a key directory another user took is that
// directory's refusal, as for OpenKeyFile's lease.
func TestReadOnlyLockFile(t *testing.T) {
	text := keyFileText(t, "one key")
	t.Run("another owner", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), "not a key file\n", 0o600)
		wideLockFile(0o600)(t, path+lockSuffix)
		stubGeteuid(t, os.Geteuid()+1)
		o, err := OpenKeyFileReadOnly(t.Context(), path)
		if o != nil {
			t.Error("OpenKeyFileReadOnly answered an Opener")
		}
		checkErr(t, err, path+lockSuffix, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned}, []error{ErrKeyFileFormat})
	})
	t.Run("refused in another user's directory", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), text, 0o600)
		dir := filepath.Dir(path)
		taken := false
		stubLstatInRoot(t, func(root *os.Root, name string) (fs.FileInfo, error) {
			if name == filepath.Base(path)+lockSuffix {
				taken = true
				return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.EACCES}
			}
			return root.Lstat(name)
		})
		stubCheckDataDir(t, func(d string) (*filesafe.Reach, error) {
			if taken && d == dir {
				return nil, fmt.Errorf("%w: ownership could not be determined: %w", filesafe.ErrNotOwned,
					&fs.PathError{Op: "open", Path: d, Err: syscall.EACCES})
			}
			return filesafe.CheckDataDir(d)
		})
		o, err := OpenKeyFileReadOnly(t.Context(), path)
		if o != nil {
			t.Error("OpenKeyFileReadOnly answered an Opener")
		}
		checkErr(t, err, dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}, nil)
	})
}

// TestReadOnlyRaced checks the reads again of a key file replaced between
// the read's check and its open (filesafe.ErrRaced, as racedOnce makes it):
// one race reads the file again and opens it, and a file replaced at every
// read is refused with ErrRaced once readTries reads have run.
func TestReadOnlyRaced(t *testing.T) {
	t.Run("once", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
		racedOnce(t, path)
		if got := openReadOnly(t, path).s.KeyIDs().Current; got != vectorIDs(t)["K1"] {
			t.Errorf("KeyIDs().Current = %q, want K1's", got)
		}
	})
	t.Run("every read", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
		reads := 0
		stubOpenRegularNoFollow(t, func(_ *os.Root, name string) (*os.File, os.FileInfo, error) {
			reads++
			return nil, nil, fmt.Errorf("%w: %w", filesafe.ErrRaced, openRefused(name, syscall.ENOENT))
		})
		o, err := OpenKeyFileReadOnly(t.Context(), path)
		if o != nil {
			t.Error("OpenKeyFileReadOnly answered an Opener")
		}
		checkErr(t, err, path, []error{filesafe.ErrRaced}, []error{ErrNoKey})
		if reads != readTries {
			t.Errorf("the key file was read %d times, want %d", reads, readTries)
		}
	})
}
