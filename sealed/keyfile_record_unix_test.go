//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/filesafe"
)

// writeRecord is the write record beside a key file: the key ids proven
// durable, then the ids of each file a write may have left at the path.
type writeRecord struct {
	prior     KeyIDs
	attempted []KeyIDs
}

var (
	recordLineRE = regexp.MustCompile(`^(prior|attempted)((?: [0-9a-f]{32}){0,2})$`)
	keyRun       = regexp.MustCompile(`[0-9A-Fa-f]{64}`)
)

// readRecord reads the write record beside the key file at path with this
// test's own reading of docs/format.md's grammar: the version line, a prior
// line of 0 to 2 ids, then 1 or 2 attempted lines of 1 or 2 ids, each line
// ending in LF, at mode 0600, holding no key.
func readRecord(t *testing.T, path string) (writeRecord, bool) {
	t.Helper()
	name := path + recordSuffix
	fi, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return writeRecord{}, false
	}
	if err != nil {
		t.Fatalf("Lstat(the write record): %v", err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("the write record's mode = %v, want -rw-------", fi.Mode())
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read the write record: %v", err)
	}
	if keyRun.Match(data) {
		t.Errorf("the write record %q holds a key-length hex run", data)
	}
	text, ok := strings.CutSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")
	if !ok || lines[0] != "sealed-key-write/v1" || len(lines) < 3 || len(lines) > 4 {
		t.Fatalf("the write record %q is not version 1 text of 3 or 4 lines ending in LF", data)
	}
	var rec writeRecord
	for i, line := range lines[1:] {
		word := "attempted"
		if i == 0 {
			word = "prior"
		}
		m := recordLineRE.FindStringSubmatch(line)
		if m == nil || m[1] != word || (word == "attempted" && m[2] == "") {
			t.Fatalf("the write record's line %d is %q, want a %s line", i+2, line, word)
		}
		var ids KeyIDs
		if f := strings.Fields(m[2]); len(f) > 0 {
			ids.Current = f[0]
			if len(f) > 1 {
				ids.Previous = f[1]
			}
		}
		if i == 0 {
			rec.prior = ids
		} else {
			rec.attempted = append(rec.attempted, ids)
		}
	}
	return rec, true
}

// recordText is the write record of prior and attempted in docs/format.md's
// grammar.
func recordText(prior KeyIDs, attempted ...KeyIDs) string {
	line := func(word string, ids KeyIDs) string {
		for _, id := range []string{ids.Current, ids.Previous} {
			if id != "" {
				word += " " + id
			}
		}
		return word + "\n"
	}
	text := "sealed-key-write/v1\n" + line("prior", prior)
	for _, a := range attempted {
		text += line("attempted", a)
	}
	return text
}

func checkRecord(t *testing.T, path string, want writeRecord) {
	t.Helper()
	got, ok := readRecord(t, path)
	switch {
	case !ok:
		t.Errorf("no write record beside the key file, want %+v", want)
	case got.prior != want.prior || !slices.Equal(got.attempted, want.attempted):
		t.Errorf("the write record = %+v, want %+v", got, want)
	}
}

func checkNoRecord(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path + recordSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(the write record) = %v; want none", err)
	}
}

// writeLog records the path of each write the writeFile seam passes to
// filesafe. While durable is false, a key file's write answers Durable
// false once it reached the path; a write record's never does.
type writeLog struct {
	paths   []string
	mu      sync.Mutex
	durable bool
}

func logWrites(t *testing.T) *writeLog {
	t.Helper()
	w := &writeLog{durable: true}
	stubWriteFile(t, func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := filesafe.WriteFile(ctx, p, data, opts...)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.paths = append(w.paths, p)
		if err == nil && !w.durable && !strings.HasSuffix(p, recordSuffix) {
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

// writes returns how many writes to name the log saw, or to any path for "".
func (w *writeLog) writes(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, p := range w.paths {
		if name == "" || p == name {
			n++
		}
	}
	return n
}

// renameFails makes the writeFile seam answer a rename error with EIO for
// each write of the key file at path, after the write took effect when
// took is true: POSIX rename(2) leaves the new name unaffected on a
// failure "for any reason other than [EIO]", and an NFS rename whose reply
// was lost has taken effect. A write record's writes pass to filesafe. The
// flag it returns turns it off.
func renameFails(t *testing.T, path string, took bool) *bool {
	t.Helper()
	on := true
	stubWriteFile(t, func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if !on || p != path {
			return filesafe.WriteFile(ctx, p, data, opts...)
		}
		if took {
			if _, err := filesafe.WriteFile(ctx, p, data, opts...); err != nil {
				return filesafe.Result{}, err
			}
		}
		return filesafe.Result{}, &filesafe.WriteError{Phase: filesafe.PhaseRename, Err: syscall.EIO}
	})
	return &on
}

// TestWriteRecord checks the write record of docs/durability.md "Writes that
// survive a power loss": before each key write, Create, Rotate and Retire
// record the ids proven durable and the ids of each file the write may
// leave; a write filesafe reports durable removes the record, and one it
// could not report durable keeps it. A record filesafe could not report
// durable, or could not write, stops the call before the key file is
// touched (fsync(2): only the sync of that write proves it).
func TestWriteRecord(t *testing.T) {
	t.Run("Create", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		w := logWrites(t)
		w.setDurable(false)
		var attempted []KeyIDs
		for _, try := range []string{"first", "retry"} {
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("%s Create = %v, want ErrNotDurable", try, err)
			}
			attempted = append(attempted, lineIDs(readKeyLines(t, path)))
			checkRecord(t, path, writeRecord{attempted: attempted})
		}
		w.setDurable(true)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create once durable: %v", err)
		}
		checkNoRecord(t, path)
	})
	t.Run("Rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		checkNoRecord(t, path)
		ids := f.Sealer().KeyIDs()
		w := logWrites(t)
		w.setDurable(false)
		var attempted []KeyIDs
		for _, try := range []string{"first", "retry"} {
			if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("%s Rotate = %v, want ErrNotDurable", try, err)
			}
			attempted = append(attempted, lineIDs(readKeyLines(t, path)))
			checkRecord(t, path, writeRecord{prior: ids, attempted: attempted})
		}
		w.setDurable(true)
		if err := f.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate once durable: %v", err)
		}
		checkNoRecord(t, path)
	})
	t.Run("Retire", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		if err := f.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate: %v", err)
		}
		ids := f.Sealer().KeyIDs()
		w := logWrites(t)
		w.setDurable(false)
		if err := f.Retire(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Retire = %v, want ErrNotDurable", err)
		}
		checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{{Current: ids.Current}}})
		w.setDurable(true)
		if err := f.Retire(t.Context()); err != nil {
			t.Fatalf("Retire once durable: %v", err)
		}
		checkNoRecord(t, path)
	})
	for _, tc := range []struct {
		name   string
		answer func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error)
		is     error
	}{
		{"not durable", func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
			res, err := filesafe.WriteFile(ctx, p, data, opts...)
			res.Durable = false
			return res, err
		}, ErrNotDurable},
		{"failing", func(context.Context, string, []byte, ...filesafe.WriteOption) (filesafe.Result, error) {
			return filesafe.Result{}, &filesafe.WriteError{Phase: filesafe.PhaseTempWrite, Err: syscall.ENOSPC}
		}, syscall.ENOSPC},
	} {
		for _, start := range []struct {
			name  string
			open  func(t *testing.T, path string) *KeyFile
			write func(*KeyFile, context.Context) error
		}{{"Create", openKeyless, (*KeyFile).Create}, {"Rotate", createKeyFile, (*KeyFile).Rotate}} {
			t.Run(start.name+" with its record "+tc.name, func(t *testing.T) {
				path := filepath.Join(privateDir(t), "sealing.key")
				f := start.open(t, path)
				ids := f.Sealer().KeyIDs()
				before := statePath(t, path)
				on := true
				stubWriteFile(t, func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
					switch {
					case !on:
						return filesafe.WriteFile(ctx, p, data, opts...)
					case p == path+recordSuffix:
						return tc.answer(ctx, p, data, opts...)
					}
					t.Errorf("%s wrote %s before its record was durable", start.name, p)
					return filesafe.WriteFile(ctx, p, data, opts...)
				})
				checkErr(t, start.write(f, t.Context()), path+recordSuffix, []error{tc.is}, []error{ErrKeyExists, ErrKeyFileChanged})
				checkUnchanged(t, path, before)
				if got := f.Sealer().KeyIDs(); got != ids {
					t.Errorf("KeyIDs = %+v, want %+v kept", got, ids)
				}
				on = false
				if err := start.write(f, t.Context()); err != nil {
					t.Fatalf("%s with the record durable: %v", start.name, err)
				}
				checkNoRecord(t, path)
			})
		}
	}
}

// TestRecordRecovery checks how OpenKeyFile answers a write record beside
// a key file (docs/durability.md "Writes that survive a power loss"): no
// later sync can prove a rename whose own sync failed (fsync(2) reports a
// writeback error only to descriptors open when it was recorded), so an
// opener that finds a file the record names as written publishes it again
// as a new write, and serves its keys only once filesafe reports that write
// durable. A file the record does not name opens with no write and drops
// the record; a record it cannot read is refused, as a key file would be.
func TestRecordRecovery(t *testing.T) {
	// rotated is a key file whose Rotate wrote and could not install, its
	// KeyFile closed: the ids installed before and the ids written.
	rotated := func(t *testing.T) (path string, ids, written KeyIDs) {
		t.Helper()
		path = filepath.Join(privateDir(t), "sealing.key")
		a := createKeyFile(t, path)
		ids = a.Sealer().KeyIDs()
		on := notDurable(t)
		if err := a.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		written = lineIDs(readKeyLines(t, path))
		checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written}})
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		return path, ids, written
	}
	t.Run("a waiting opener", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			a := createKeyFile(t, path)
			ids := a.Sealer().KeyIDs()
			w := logWrites(t)
			w.setDurable(false)
			if err := a.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Rotate = %v, want ErrNotDurable", err)
			}
			written := lineIDs(readKeyLines(t, path))
			checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written}})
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
			before := w.writes(path)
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
			if n := w.writes(path) - before; n != 1 {
				t.Errorf("the waiting OpenKeyFile wrote the key file %d times, want 1: the file it found, again", n)
			}
			checkNoRecord(t, path)
		})
	})
	for _, tc := range []struct {
		name string
		fail func(t *testing.T, path string) (lift func())
		is   error
	}{
		{"not durable", func(t *testing.T, _ string) func() {
			on := notDurable(t)
			return func() { *on = false }
		}, ErrNotDurable},
		{"failing", func(t *testing.T, path string) func() {
			on := true
			stubWriteFile(t, func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				if on && p == path {
					return filesafe.Result{}, &filesafe.WriteError{Phase: filesafe.PhaseTempWrite, Err: syscall.ENOSPC}
				}
				return filesafe.WriteFile(ctx, p, data, opts...)
			})
			return func() { on = false }
		}, syscall.ENOSPC},
	} {
		t.Run("its write "+tc.name, func(t *testing.T) {
			path, ids, written := rotated(t)
			lift := tc.fail(t, path)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, path, []error{tc.is}, []error{ErrKeyFileFormat, ErrUnsafeKeyFile})
			checkNoLease(t, path)
			checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written}})
			if got := lineIDs(readKeyLines(t, path)); got != written {
				t.Errorf("the path holds %+v, want the written %+v", got, written)
			}
			lift()
			if got := openKeyFile(t, path).Sealer().KeyIDs(); got != written {
				t.Errorf("KeyIDs once the write is durable = %+v, want %+v", got, written)
			}
			checkNoRecord(t, path)
		})
	}
	for _, tc := range []struct {
		name  string
		place func(t *testing.T, path string, ids KeyIDs) KeyIDs
	}{
		// The installed file is what a rename that never landed leaves.
		{"the installed keys", func(t *testing.T, path string, ids KeyIDs) KeyIDs {
			return ids
		}},
		{"another key file", func(t *testing.T, path string, _ KeyIDs) KeyIDs {
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "two keys")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			v := vectorIDs(t)
			return KeyIDs{Current: v["K2"], Previous: v["K1"]}
		}},
	} {
		t.Run(tc.name+" at the path", func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			a := createKeyFile(t, path)
			ids := a.Sealer().KeyIDs()
			installed := statePath(t, path).data
			on := notDurable(t)
			if err := a.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Rotate = %v, want ErrNotDurable", err)
			}
			*on = false
			checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{lineIDs(readKeyLines(t, path))}})
			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(installed), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("put the installed file back: %v", err)
			}
			want := tc.place(t, path, ids)
			w := logWrites(t)
			if got := openKeyFile(t, path).Sealer().KeyIDs(); got != want {
				t.Errorf("KeyIDs = %+v, want the path's %+v", got, want)
			}
			if n := w.writes(""); n != 0 {
				t.Errorf("OpenKeyFile wrote %d files, want none", n)
			}
			checkNoRecord(t, path)
		})
	}
	t.Run("no key file", func(t *testing.T) {
		path, ids, written := rotated(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		openKeyless(t, path)
		checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written}})
	})
	text := keyFileText(t, "one key")
	k1 := KeyIDs{Current: vectorIDs(t)["K1"]}
	for _, tc := range []struct {
		name  string
		place func(t *testing.T, name string)
		is    []error
	}{
		{"open to group", func(t *testing.T, name string) {
			if err := os.WriteFile(name, []byte(recordText(k1, k1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(name, 0o640); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile}},
		{"not a record", func(t *testing.T, name string) {
			if err := os.WriteFile(name, []byte("not a write record\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrKeyFileFormat}},
		{"a symlink", func(t *testing.T, name string) {
			target := filepath.Join(t.TempDir(), "elsewhere.pending")
			if err := os.WriteFile(target, []byte(recordText(k1, k1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, name); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrSymlinkTarget}},
		{"a directory", func(t *testing.T, name string) {
			if err := os.Mkdir(name, 0o700); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular}},
	} {
		t.Run("a record "+tc.name, func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), text, 0o600)
			tc.place(t, path+recordSuffix)
			before := statePath(t, path+recordSuffix)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, path+recordSuffix, tc.is, nil)
			checkNoLease(t, path)
			checkUnchanged(t, path+recordSuffix, before)
		})
	}
	t.Run("a clean key file", func(t *testing.T) {
		path := writeKeyFile(t, privateDir(t), text, 0o600)
		w := logWrites(t)
		if got := openKeyFile(t, path).Sealer().KeyIDs(); got != k1 {
			t.Errorf("KeyIDs = %+v, want %+v", got, k1)
		}
		if n := w.writes(""); n != 0 {
			t.Errorf("OpenKeyFile wrote %d files, want none", n)
		}
		checkNoRecord(t, path)
	})
}

// TestRecordReconcile checks a KeyFile that finds its installed keys at the
// path again while it holds a write record, a Rotate's rename undone by a
// person here: it publishes the installed file again as a new write before
// the record goes, since nothing proves the file there durable, and keeps
// the record while filesafe cannot report that write durable.
func TestRecordReconcile(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	ids := f.Sealer().KeyIDs()
	installed := statePath(t, path).data
	on := notDurable(t)
	if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Rotate = %v, want ErrNotDurable", err)
	}
	*on = false
	written := lineIDs(readKeyLines(t, path))
	if _, err := filesafe.WriteFile(t.Context(), path, []byte(installed), filesafe.WithMode(0o600)); err != nil {
		t.Fatalf("put the installed file back: %v", err)
	}
	w := logWrites(t)
	w.setDurable(false)
	checkErr(t, f.Retire(t.Context()), path, []error{ErrNotDurable}, []error{ErrKeyFileChanged})
	if n := w.writes(path); n != 1 {
		t.Errorf("Retire wrote the key file %d times, want 1: the installed file, again", n)
	}
	checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written, ids}})
	w.setDurable(true)
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire with the rewrite durable: %v", err)
	}
	if n := w.writes(path); n != 2 {
		t.Errorf("the two Retires wrote the key file %d times, want 2", n)
	}
	checkNoRecord(t, path)
	checkSeals(t, f.Sealer(), ids)
}

// TestAmbiguousRename checks a write whose rename failed with EIO, after
// which the path may hold either file (POSIX rename(2): the new name is
// left unaffected on any failure "other than [EIO]"): the call answers
// ErrNotDurable, keeps the lease and records both files, so the next call
// takes either as its own, and the next opener publishes the written one
// again before serving it.
func TestAmbiguousRename(t *testing.T) {
	t.Run("Create, the rename done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := renameFails(t, path, true)
		checkErr(t, f.Create(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyExists})
		written := lineIDs(readKeyLines(t, path))
		checkRecord(t, path, writeRecord{attempted: []KeyIDs{written}})
		checkNoKey(t, f.Sealer())
		checkInUse(t, path)
		*on = false
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		w := logWrites(t)
		if got := openKeyFile(t, path).Sealer().KeyIDs(); got != written {
			t.Errorf("a new OpenKeyFile's KeyIDs = %+v, want the written %+v", got, written)
		}
		if n := w.writes(path); n != 1 {
			t.Errorf("OpenKeyFile wrote the key file %d times, want 1", n)
		}
		checkNoRecord(t, path)
	})
	t.Run("Create, the rename not done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := renameFails(t, path, false)
		checkErr(t, f.Create(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyExists})
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing at the path", err)
		}
		if rec, ok := readRecord(t, path); !ok || rec.prior != (KeyIDs{}) || len(rec.attempted) != 1 || rec.attempted[0].Current == "" || rec.attempted[0].Previous != "" {
			t.Errorf("the write record = %+v, %v; want no prior ids and the one written key", rec, ok)
		}
		checkLeaseHeld(t, path)
		*on = false
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create retried: %v", err)
		}
		checkNoRecord(t, path)
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
	t.Run("Rotate, the rename done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := renameFails(t, path, true)
		checkErr(t, f.Rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
		checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{lineIDs(readKeyLines(t, path))}})
		checkSeals(t, f.Sealer(), ids)
		*on = false
		checkRotateRetry(t, f, path, ids)
	})
	t.Run("Rotate, the rename not done", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := renameFails(t, path, false)
		checkErr(t, f.Rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
		if got := lineIDs(readKeyLines(t, path)); got != ids {
			t.Errorf("the path holds %+v, want the installed %+v", got, ids)
		}
		*on = false
		w := logWrites(t)
		if err := f.Retire(t.Context()); err != nil {
			t.Fatalf("Retire over the installed file = %v, want nil", err)
		}
		if n := w.writes(path); n != 1 {
			t.Errorf("Retire wrote the key file %d times, want 1: the installed file, again", n)
		}
		checkNoRecord(t, path)
		checkSeals(t, f.Sealer(), ids)
	})
	for _, took := range []bool{true, false} {
		name := map[bool]string{true: "done", false: "not done"}[took]
		t.Run("Rotate retried over its earlier write, the rename "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			ids := f.Sealer().KeyIDs()
			on := notDurable(t)
			if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Rotate = %v, want ErrNotDurable", err)
			}
			*on = false
			first := lineIDs(readKeyLines(t, path))
			r := renameFails(t, path, took)
			checkErr(t, f.Rotate(t.Context()), path, []error{ErrNotDurable, syscall.EIO}, []error{ErrKeyFileChanged})
			rec, ok := readRecord(t, path)
			if !ok || rec.prior != ids || len(rec.attempted) != 2 || rec.attempted[0] != first || rec.attempted[1].Previous != ids.Current {
				t.Errorf("the write record = %+v, %v; want prior %+v, then %+v and the retry's ring", rec, ok, ids, first)
			}
			at := lineIDs(readKeyLines(t, path))
			if (at == first) == took {
				t.Errorf("the path holds %+v, want the retry's write %v", at, took)
			}
			*r = false
			checkErr(t, f.Retire(t.Context()), path, []error{ErrNotDurable}, []error{ErrKeyFileChanged})
			if err := f.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			w := logWrites(t)
			if got := openKeyFile(t, path).Sealer().KeyIDs(); got != at {
				t.Errorf("a new OpenKeyFile's KeyIDs = %+v, want the path's %+v", got, at)
			}
			if n := w.writes(path); n != 1 {
				t.Errorf("OpenKeyFile wrote the key file %d times, want 1", n)
			}
			checkNoRecord(t, path)
		})
	}
}

// killedWriteChild names the helper mode of TestRecordAfterKill.
const killedWriteChild = "SEALED_TEST_KILLED_WRITE"

// TestRecordAfterKill checks a holder killed after its rename and before it
// acted on the sync's verdict, so no call answered ErrNotDurable: this test
// binary, started again, rotates sealing.key and SIGKILLs itself once the
// key file's write returns (signal(7): SIGKILL cannot be caught). Its write
// record survives it, so the next opener publishes the file again before it
// serves the keys.
func TestRecordAfterKill(t *testing.T) {
	if os.Getenv(killedWriteChild) != "" {
		killedRotate(t)
		return
	}
	path := filepath.Join(privateDir(t), "sealing.key")
	a := createKeyFile(t, path)
	ids := a.Sealer().KeyIDs()
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRecordAfterKill$", "-test.count=1")
	cmd.Dir = filepath.Dir(path)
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
	checkRecord(t, path, writeRecord{prior: ids, attempted: []KeyIDs{written}})
	w := logWrites(t)
	if got := openKeyFile(t, path).Sealer().KeyIDs(); got != written {
		t.Errorf("KeyIDs after the child's death = %+v, want the written %+v", got, written)
	}
	if n := w.writes(path); n != 1 {
		t.Errorf("OpenKeyFile wrote the key file %d times, want 1", n)
	}
	checkNoRecord(t, path)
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
	stubWriteFile(t, func(ctx context.Context, p string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		res, err := filesafe.WriteFile(ctx, p, data, opts...)
		if p == path {
			if kerr := syscall.Kill(os.Getpid(), syscall.SIGKILL); kerr != nil {
				t.Fatalf("SIGKILL: %v", kerr)
			}
			select {}
		}
		return res, err
	})
	err = f.Rotate(t.Context())
	t.Errorf("Rotate returned %v, want the process killed first", err)
}
