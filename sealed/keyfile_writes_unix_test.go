//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/filesafe"
)

// pathState is what is at a path: its bytes, or its link target, and its
// identity (filesafe.Identify of its Lstat).
type pathState struct {
	id     filesafe.FileIdentity
	data   string
	absent bool
}

func statePath(t *testing.T, path string) pathState {
	t.Helper()
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return pathState{absent: true}
	}
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	s := pathState{id: filesafe.Identify(fi)}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		s.data, err = os.Readlink(path)
	case fi.Mode().IsRegular():
		var b []byte
		b, err = os.ReadFile(path)
		s.data = string(b)
	}
	if err != nil {
		t.Fatalf("read the path: %v", err)
	}
	return s
}

// holdOpen keeps the file at path open until the test ends, so a file made
// after it is replaced or removed gets another inode number: an open file
// outlives its last link (rename(2), unlink(2)), and ext4 can hand a freed
// number to the next file it makes.
func holdOpen(t *testing.T, path string) {
	t.Helper()
	kept, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kept.Close() }) // opened read-only: its close loses nothing
}

// checkUnchanged checks that path holds what before recorded, the same file
// included.
func checkUnchanged(t *testing.T, path string, before pathState) {
	t.Helper()
	fi, err := os.Lstat(path)
	switch {
	case before.absent:
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing at the path, as before", err)
		}
		return
	case err != nil:
		t.Fatalf("Lstat: %v", err)
	}
	if !before.id.Matches(fi) {
		t.Error("another file is at the path")
	}
	if after := statePath(t, path); after.data != before.data {
		t.Errorf("the path holds %q, want %q kept", after.data, before.data)
	}
}

// checkSeals checks that s seals under the key ids want names and opens
// what it sealed with current true.
func checkSeals(t *testing.T, s *Sealer, want KeyIDs) {
	t.Helper()
	if got := s.KeyIDs(); got != want {
		t.Errorf("KeyIDs = %+v, want %+v", got, want)
	}
	v, err := s.SealAtRest("example/writes", []byte("x"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	if p, cur, err := s.OpenAtRest("example/writes", v); err != nil || !cur || string(p) != "x" {
		t.Errorf("OpenAtRest = %q, %v, %v; want x, true, nil", p, cur, err)
	}
}

// TestKeyFileWrites checks what each write leaves at the path, read with
// this test's own reading of docs/format.md's grammar: Create one current
// line; Rotate a new current key, then the old one as previous; Retire the
// current key alone. Each file is at 0600 by the open descriptor's fstat
// (filesafe's WithMode: the published file holds the mode), each id is the
// RFC 5869 §2.3 transcription's, and the Sealer's KeyIDs name them.
func TestKeyFileWrites(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := openKeyless(t, path)
	s := f.Sealer()
	written := func(t *testing.T, words ...string) []keyLine {
		t.Helper()
		lines := readKeyLines(t, path)
		if len(lines) != len(words) {
			t.Fatalf("the key file holds %d keys, want %d", len(lines), len(words))
		}
		for i, w := range words {
			if lines[i].word != w {
				t.Errorf("key line %d is %s, want %s", i+1, lines[i].word, w)
			}
		}
		kf, err := os.Open(path)
		if err != nil {
			t.Fatalf("open the key file: %v", err)
		}
		defer func() { _ = kf.Close() }()
		fi, err := kf.Stat()
		if err != nil {
			t.Fatalf("fstat: %v", err)
		}
		if got := fi.Mode(); got != 0o600 {
			t.Errorf("the key file's mode = %v, want -rw-------", got)
		}
		if got, want := s.KeyIDs(), lineIDs(lines); got != want {
			t.Errorf("KeyIDs = %+v, want the file's %+v", got, want)
		}
		return lines
	}
	if err := f.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	created := written(t, "current")
	if err := f.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	rotated := written(t, "current", "previous")
	if rotated[1].key != created[0].key {
		t.Error("Rotate did not keep the old current key as previous")
	}
	if rotated[0].key == created[0].key {
		t.Error("Rotate kept the old key current")
	}
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if retired := written(t, "current"); retired[0].key != rotated[0].key {
		t.Error("Retire did not keep the current key")
	}
}

// TestCreate checks Create against its godoc: it makes a missing directory,
// one level only, at 0700 and the key file at 0600; a Sealer taken before
// it seals after it (the Sealer godoc: it reads the keys at each call); a
// second Create is ErrKeyExists; and with anything at the path, Create is
// ErrKeyExists, leaves the path's bytes and identity (filesafe.Identify) as
// they were, and holds no key and no lease.
func TestCreate(t *testing.T) {
	t.Run("missing directory", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := openKeyless(t, path)
		s := f.Sealer()
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create: %v", err)
		}
		for name, want := range map[string]fs.FileMode{dir: fs.ModeDir | 0o700, path: 0o600} {
			if fi, err := os.Lstat(name); err != nil || fi.Mode() != want {
				t.Errorf("Lstat(%s) = %v, %v; want mode %v", name, fi.Mode(), err, want)
			}
		}
		checkSeals(t, s, lineIDs(readKeyLines(t, path)))
		if err := f.Create(t.Context()); !errors.Is(err, ErrKeyExists) {
			t.Errorf("second Create = %v, want ErrKeyExists", err)
		}
		checkInUse(t, path)
	})
	t.Run("two levels missing", func(t *testing.T) {
		parent := filepath.Join(privateDir(t), "a")
		path := filepath.Join(parent, "keys", "sealing.key")
		f := openKeyless(t, path)
		checkErr(t, f.Create(t.Context()), filepath.Join(parent, "keys"), []error{fs.ErrNotExist}, []error{ErrKeyExists, ErrUnsafeKeyFile})
		if _, err := os.Lstat(parent); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the parent) = %v; want none made", err)
		}
		if f.st.src.lease != nil {
			t.Error("the KeyFile holds the lease")
		}
	})
	text := keyFileText(t, "one key")
	for _, tc := range []struct {
		name  string
		place func(t *testing.T, path string)
	}{
		{"key file", func(t *testing.T, path string) { writeKeyFile(t, filepath.Dir(path), text, 0o600) }},
		{"empty file", func(t *testing.T, path string) { writeKeyFile(t, filepath.Dir(path), "", 0o600) }},
		{"directory", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "elsewhere.key")
			if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run("a "+tc.name+" at the path", func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			tc.place(t, path)
			before := statePath(t, path)
			if err := f.Create(t.Context()); !errors.Is(err, ErrKeyExists) {
				t.Errorf("Create = %v, want ErrKeyExists", err)
			}
			checkUnchanged(t, path, before)
			if f.st.src.lease != nil {
				t.Error("the KeyFile holds the lease")
			}
			checkNoLease(t, path)
			checkNoKey(t, f.Sealer())
		})
	}
	// With no uninstalled write of its own, whatever is at the path is not this
	// KeyFile's, so a read that cannot tell what it is still answers
	// ErrKeyExists, as the Create godoc says of any file at the path.
	t.Run("a file at the path its read cannot open", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		writeKeyFile(t, filepath.Dir(path), text, 0o600)
		stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
			return nil, nil, openRefused(name, syscall.EIO)
		})
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), path, []error{ErrKeyExists, syscall.EIO}, nil)
		checkUnchanged(t, path, before)
		if f.st.src.lease != nil {
			t.Error("the KeyFile holds the lease")
		}
		checkNoLease(t, path)
	})
}

// TestCreateConcurrent checks that one KeyFile holds a key file at a time
// (the KeyFile godoc; flock(2): an exclusive lock excludes every other open
// file description): of eight keyless KeyFiles whose Creates run at once
// with 200 ms contexts, one answers nil and seven ErrKeyFileInUse at their
// deadline, and the file holds the winner's key. After the winner's Close a
// loser's Create, and one that waited while another holder wrote, is
// ErrKeyExists, writes nothing and holds no lease.
func TestCreateConcurrent(t *testing.T) {
	t.Run("a Create waiting while another holder writes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			waiter := openKeyless(t, path)
			holder, err := filesafe.TryLease(path + lockSuffix)
			if err != nil {
				t.Fatalf("TryLease: %v", err)
			}
			created := make(chan error, 1)
			go func() { created <- waiter.Create(t.Context()) }()
			synctest.Wait()
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "one key")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("the holder's write: %v", err)
			}
			before := statePath(t, path)
			if err := holder.Close(); err != nil {
				t.Fatalf("release the holder's lease: %v", err)
			}
			if err := <-created; !errors.Is(err, ErrKeyExists) {
				t.Errorf("the waiting Create = %v, want ErrKeyExists", err)
			}
			checkUnchanged(t, path, before)
			if waiter.st.src.lease != nil {
				t.Error("the waiting KeyFile holds the lease after ErrKeyExists")
			}
		})
	})
	// The fake clock reaches the deadline only once every Create is blocked:
	// the winner's writes are done and the losers wait on the lease.
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		files := make([]*KeyFile, 8)
		for i := range files {
			files[i] = openKeyless(t, path)
		}
		errs := make([]error, len(files))
		var wg sync.WaitGroup
		for i, f := range files {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
				defer cancel()
				errs[i] = f.Create(ctx)
			})
		}
		wg.Wait()
		winner := -1
		for i, err := range errs {
			switch {
			case err == nil && winner >= 0:
				t.Errorf("Creates %d and %d both answered nil", winner, i)
			case err == nil:
				winner = i
			case !errors.Is(err, ErrKeyFileInUse) || !errors.Is(err, context.DeadlineExceeded):
				t.Errorf("Create %d = %v, want ErrKeyFileInUse and context.DeadlineExceeded", i, err)
			}
		}
		if winner < 0 {
			t.Fatal("no Create answered nil")
		}
		if got, want := lineIDs(readKeyLines(t, path)).Current, files[winner].Sealer().KeyIDs().Current; got != want {
			t.Errorf("the key file's id = %s, want the winner's %s", got, want)
		}
		if err := files[winner].Close(); err != nil {
			t.Fatalf("Close the winner: %v", err)
		}
		loser := files[(winner+1)%len(files)]
		before := statePath(t, path)
		if err := loser.Create(t.Context()); !errors.Is(err, ErrKeyExists) {
			t.Errorf("a loser's Create after the winner's Close = %v, want ErrKeyExists", err)
		}
		checkUnchanged(t, path, before)
		if loser.st.src.lease != nil {
			t.Error("the loser holds the lease after ErrKeyExists")
		}
		checkNoLease(t, path)
	})
}

// TestRotateRetire checks the rotation rules of the Rotate and Retire godoc,
// which Tink's keyset.Manager shares (the primary key is never removed): a
// second Rotate before Retire is ErrRotationPending and writes nothing;
// Retire with no previous key answers nil and leaves the file as it was,
// the same file included; both answer ErrNoKey on a keyless KeyFile.
func TestRotateRetire(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	t.Run("keyless", func(t *testing.T) {
		f := openKeyless(t, path)
		for name, write := range map[string]func(context.Context) error{"Rotate": f.Rotate, "Retire": f.Retire} {
			if err := write(t.Context()); !errors.Is(err, ErrNoKey) {
				t.Errorf("%s = %v, want ErrNoKey", name, err)
			}
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing written", err)
		}
	})
	f := createKeyFile(t, path)
	if err := f.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	ids := f.Sealer().KeyIDs()
	before := statePath(t, path)
	if err := f.Rotate(t.Context()); !errors.Is(err, ErrRotationPending) {
		t.Errorf("second Rotate = %v, want ErrRotationPending", err)
	}
	checkUnchanged(t, path, before)
	if got := f.Sealer().KeyIDs(); got != ids {
		t.Errorf("KeyIDs after the refused Rotate = %+v, want %+v", got, ids)
	}
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	retired := statePath(t, path)
	if err := f.Retire(t.Context()); err != nil {
		t.Errorf("second Retire = %v, want nil", err)
	}
	checkUnchanged(t, path, retired)
	checkSeals(t, f.Sealer(), KeyIDs{Current: ids.Current})
}

// TestRingAcrossRotation checks a key file's ring the way Tink's keysets
// define one ("Keysets": the primary key encrypts, and decryption tries
// every key): after Rotate a value of the old key opens with current false
// and, sealed again, with current true; after Retire the old key's values
// are ErrInvalid and the re-sealed one still opens.
func TestRingAcrossRotation(t *testing.T) {
	const purpose Purpose = "example/rotation"
	f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
	s := f.Sealer()
	vals := map[string]string{}
	for _, k := range kinds {
		vals[k.name] = mustSeal(t, k, s, purpose, []byte(k.name))
	}
	if err := f.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	resealed := map[string]string{}
	for _, k := range kinds {
		p, cur, err := k.open(s)(purpose, vals[k.name])
		if err != nil || cur || string(p) != k.name {
			t.Errorf("%s: the old key's value after Rotate = %q, %v, %v; want %s, false, nil", k.name, p, cur, err, k.name)
		}
		resealed[k.name] = mustSeal(t, k, s, purpose, p)
		if _, cur, err := k.open(s)(purpose, resealed[k.name]); err != nil || !cur {
			t.Errorf("%s: the value sealed again = %v, %v; want current", k.name, cur, err)
		}
	}
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	for _, k := range kinds {
		if p, cur, err := k.open(s)(purpose, vals[k.name]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: the old key's value after Retire = %q, %v, %v; want ErrInvalid", k.name, p, cur, err)
		}
		if p, cur, err := k.open(s)(purpose, resealed[k.name]); err != nil || !cur || string(p) != k.name {
			t.Errorf("%s: the value sealed again, after Retire = %q, %v, %v", k.name, p, cur, err)
		}
	}
}

// TestMACAcrossRotation checks VerifyMAC on a key file across a rotation
// (the VerifyMAC godoc; RFC 2104 §2 tags compared as crypto/hmac.Equal's
// docs say): after Rotate the old key's (id, tag) verifies with current
// false and MAC answers the new key's id; after Retire it is ErrInvalid.
func TestMACAcrossRotation(t *testing.T) {
	const label Label = "example/manifest"
	msg := []byte("a manifest")
	f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
	s := f.Sealer()
	id, tag, err := s.MAC(label, msg)
	if err != nil {
		t.Fatalf("MAC: %v", err)
	}
	if err := f.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if cur, err := s.VerifyMAC(label, msg, id, tag); err != nil || cur {
		t.Errorf("VerifyMAC(the old key's tag) after Rotate = %v, %v; want false, nil", cur, err)
	}
	if newID, _, err := s.MAC(label, msg); err != nil || newID != s.KeyIDs().Current || newID == id {
		t.Errorf("MAC after Rotate = id %s, %v; want the new current key's %s", newID, err, s.KeyIDs().Current)
	}
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if cur, err := s.VerifyMAC(label, msg, id, tag); !errors.Is(err, ErrInvalid) || cur {
		t.Errorf("VerifyMAC(the old key's tag) after Retire = %v, %v; want false, ErrInvalid", cur, err)
	}
}

// TestSubkeyAcrossRotation checks the Subkey godoc on a key file: the same
// key after a restart (the KeyFile closed, the path opened again), equal
// to the RFC 5869 §2 transcription under the file's current key, and a new
// one after Rotate. The copy taken before keeps its key through Rotate and
// Retire: a New Sealer over it opens what it sealed, never with current
// false, and one over the new Subkey refuses it (RFC 5116 §2.2: FAIL
// unless the key matches).
func TestSubkeyAcrossRotation(t *testing.T) {
	const label Label = "example/cursor"
	path := filepath.Join(privateDir(t), "sealing.key")
	a := createKeyFile(t, path)
	before, err := a.Sealer().Subkey(label)
	if err != nil {
		t.Fatalf("Subkey: %v", err)
	}
	if want := refHKDF(readKeyLines(t, path)[0].key[:], nil, "sealed/subkey\x00"+string(label), keyLen); !bytes.Equal(before[:], want) {
		t.Errorf("Subkey = %x, want the current key's %x", before, want)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	b := openKeyFile(t, path)
	if again, err := b.Sealer().Subkey(label); err != nil || again != before {
		t.Errorf("Subkey after a restart = %x, %v; want %x", again, err, before)
	}
	value, err := New(before).SealAtRest("example/cursor", []byte("c"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	if err := b.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	after, err := b.Sealer().Subkey(label)
	if err != nil || after == before {
		t.Fatalf("Subkey after Rotate = %x, %v; want a new key", after, err)
	}
	if want := refHKDF(readKeyLines(t, path)[0].key[:], nil, "sealed/subkey\x00"+string(label), keyLen); !bytes.Equal(after[:], want) {
		t.Errorf("Subkey after Rotate = %x, want the new current key's %x", after, want)
	}
	if err := b.Retire(t.Context()); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if p, cur, err := New(before).OpenAtRest("example/cursor", value); err != nil || !cur || string(p) != "c" {
		t.Errorf("New(the old Subkey).OpenAtRest after Retire = %q, %v, %v; want c, true, nil", p, cur, err)
	}
	if _, _, err := New(after).OpenAtRest("example/cursor", value); !errors.Is(err, ErrInvalid) {
		t.Errorf("New(the new Subkey).OpenAtRest(the old value) = %v, want ErrInvalid", err)
	}
}

// TestKeyFileChanged checks that Rotate and Retire never write over a file
// they did not leave (the ErrKeyFileChanged godoc): with another key file
// at the path, no file, or a lock file other than the one A's lease locked
// (flock(2) locks an open file, so a new one takes a second lease), both
// answer ErrKeyFileChanged, before ErrRotationPending or Retire's nil, the
// path stays as it was, and A keeps sealing under its keys. A lease check
// whose lookup fails (EIO) answers that error and writes nothing; a later
// Rotate writes.
func TestKeyFileChanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, path string)
	}{
		{"another key file", func(t *testing.T, path string) {
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "two keys")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"no key file", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"another lock file", func(t *testing.T, path string) {
			if err := os.Remove(path + lockSuffix); err != nil {
				t.Fatal(err)
			}
			openKeyFile(t, path)
		}},
	} {
		for _, start := range []struct {
			name   string
			rotate bool
		}{{"one key", false}, {"two keys", true}} {
			t.Run(tc.name+" with "+start.name, func(t *testing.T) {
				path := filepath.Join(privateDir(t), "sealing.key")
				a := createKeyFile(t, path)
				if start.rotate {
					if err := a.Rotate(t.Context()); err != nil {
						t.Fatalf("Rotate before the change: %v", err)
					}
				}
				ids := a.Sealer().KeyIDs()
				tc.change(t, path)
				before := statePath(t, path)
				for name, write := range map[string]func(context.Context) error{"Rotate": a.Rotate, "Retire": a.Retire} {
					if err := write(t.Context()); !errors.Is(err, ErrKeyFileChanged) {
						t.Errorf("%s = %v, want ErrKeyFileChanged", name, err)
					}
				}
				checkUnchanged(t, path, before)
				checkSeals(t, a.Sealer(), ids)
			})
		}
	}
	t.Run("lease check fails", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		a := createKeyFile(t, path)
		failing := true
		stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
			if failing {
				return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EIO}
			}
			return l.Covers()
		})
		before := statePath(t, path)
		checkErr(t, a.Rotate(t.Context()), path+lockSuffix, []error{syscall.EIO}, []error{ErrKeyFileChanged})
		checkUnchanged(t, path, before)
		failing = false
		if err := a.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate with the lookup healthy: %v", err)
		}
		if got := len(readKeyLines(t, path)); got != 2 {
			t.Errorf("the key file holds %d keys after Rotate, want 2", got)
		}
	})
	// While another lock file is at the path, another KeyFile can lease it
	// and serve the file a non-durable Rotate left (flock(2) locks an open
	// file), so that file stops being this KeyFile's own: with its lock
	// file back, Retire answers ErrKeyFileChanged over it, never
	// ErrNotDurable, and writes nothing.
	t.Run("Retire after Rotate, with the lock file replaced and put back", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		a := createKeyFile(t, path)
		ids := a.Sealer().KeyIDs()
		on := notDurable(t)
		if err := a.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		lock := path + lockSuffix
		if err := os.Rename(lock, lock+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := statePath(t, path)
		checkErr(t, a.Retire(t.Context()), lock, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		if err := os.Rename(lock+".away", lock); err != nil {
			t.Fatal(err)
		}
		checkErr(t, a.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		checkUnchanged(t, path, before)
		checkSeals(t, a.Sealer(), ids)
	})
	// A key directory removed after the lease check is a missing key file
	// (open(2): ENOENT), not a directory refusal.
	for _, name := range []string{"Rotate", "Retire"} {
		t.Run(name+" with the directory removed after the lease check", func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			path := filepath.Join(dir, "sealing.key")
			a := createKeyFile(t, path)
			ids := a.Sealer().KeyIDs()
			stubCheckPrivateDir(t, func(d string) error {
				if err := os.RemoveAll(d); err != nil {
					t.Errorf("remove the key directory: %v", err)
				}
				return filesafe.CheckPrivateDir(d)
			})
			write := map[string]func(context.Context) error{"Rotate": a.Rotate, "Retire": a.Retire}[name]
			checkErr(t, write(t.Context()), path+": missing", []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile})
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(the key directory) = %v, want fs.ErrNotExist", err)
			}
			checkSeals(t, a.Sealer(), ids)
		})
	}
}

// TestKeyDirWidened checks that Rotate, Retire and a Create retried over
// its own write refuse a key directory that stopped being private (the
// ErrUnsafeKeyFile godoc; filesafe's CheckPrivateDir: group or other access
// is ErrModeTooOpen, a symlink ErrSymlinkTarget, another owner ErrNotOwned)
// with ErrUnsafeKeyFile naming it, before ErrRotationPending or Retire's
// nil, writing nothing; once it is private again, each writes.
func TestKeyDirWidened(t *testing.T) {
	for _, tc := range []struct {
		name  string
		widen func(t *testing.T, dir string) (restore func())
		is    error
	}{
		{"mode 0750", func(t *testing.T, dir string) func() {
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}, filesafe.ErrModeTooOpen},
		{"a symlink", func(t *testing.T, dir string) func() {
			moved := dir + ".moved"
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, dir); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(moved, dir); err != nil {
					t.Fatal(err)
				}
			}
		}, filesafe.ErrSymlinkTarget},
		{"another owner", func(t *testing.T, dir string) func() {
			foreign := true
			stubCheckPrivateDir(t, func(d string) error {
				if foreign && d == dir {
					return &filesafe.NotOwnedError{Name: d, Owner: int64(os.Geteuid()) + 1, EUID: int64(os.Geteuid())}
				}
				return filesafe.CheckPrivateDir(d)
			})
			return func() { foreign = false }
		}, filesafe.ErrNotOwned},
	} {
		for _, start := range []struct {
			name   string
			rotate bool
		}{{"one key", false}, {"two keys", true}} {
			t.Run(tc.name+" with "+start.name, func(t *testing.T) {
				dir := filepath.Join(privateDir(t), "keys")
				path := filepath.Join(dir, "sealing.key")
				a := createKeyFile(t, path)
				heal := a.Rotate
				if start.rotate {
					if err := a.Rotate(t.Context()); err != nil {
						t.Fatalf("Rotate before the change: %v", err)
					}
					heal = a.Retire
				}
				ids := a.Sealer().KeyIDs()
				before := statePath(t, path)
				restore := tc.widen(t, dir)
				for name, write := range map[string]func(context.Context) error{"Rotate": a.Rotate, "Retire": a.Retire} {
					t.Run(name, func(t *testing.T) {
						checkErr(t, write(t.Context()), dir, []error{ErrUnsafeKeyFile, tc.is}, []error{ErrRotationPending, ErrKeyFileChanged})
					})
				}
				checkUnchanged(t, path, before)
				checkSeals(t, a.Sealer(), ids)
				restore()
				if err := heal(t.Context()); err != nil {
					t.Errorf("the write with the directory private again = %v, want nil", err)
				}
			})
		}
	}
	t.Run("Create retried, with mode 0750", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		if err := os.Chmod(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen}, []error{ErrKeyExists, ErrKeyFileChanged, ErrNotDurable})
		checkUnchanged(t, path, before)
		checkNoKey(t, f.Sealer())
		checkLeaseHeld(t, path)
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create with the directory private again = %v, want nil over its own write", err)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
	// A key directory moved away and replaced by a symlink to it leaves the
	// lock file's path naming the lock file the lease holds, so the lease
	// check passes: the symlink is the refusal, not a changed directory.
	t.Run("Create retried, with the key directory a symlink to itself moved", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		written := lineIDs(readKeyLines(t, path))
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir+".moved", dir); err != nil {
			t.Fatal(err)
		}
		checkErr(t, f.Create(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrSymlinkTarget}, []error{ErrKeyFileChanged, ErrKeyExists})
		checkNoKey(t, f.Sealer())
		checkLeaseHeld(t, path)
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir+".moved", dir); err != nil {
			t.Fatal(err)
		}
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create with the directory back = %v, want nil", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	// A directory widened between the path's check and CheckPrivateDirInRoot
	// of the pinned one is still refused before any write.
	for _, name := range []string{"Rotate", "Retire"} {
		t.Run(name+" with the directory widened after its path check", func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			path := filepath.Join(dir, "sealing.key")
			a := createKeyFile(t, path)
			ids := a.Sealer().KeyIDs()
			widen := true
			stubCheckPrivateDir(t, func(d string) error {
				err := filesafe.CheckPrivateDir(d)
				if widen && d == dir {
					if cerr := os.Chmod(d, 0o750); cerr != nil {
						t.Errorf("chmod the key directory: %v", cerr)
					}
				}
				return err
			})
			before := statePath(t, path)
			write := map[string]func(context.Context) error{"Rotate": a.Rotate, "Retire": a.Retire}[name]
			checkErr(t, write(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen}, []error{ErrRotationPending, ErrKeyFileChanged})
			checkUnchanged(t, path, before)
			checkSeals(t, a.Sealer(), ids)
			widen = false
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := a.Rotate(t.Context()); err != nil {
				t.Errorf("Rotate with the directory private again = %v, want nil", err)
			}
		})
	}
}

// TestKeyDirSwitched checks that Rotate, Retire and a Create retried over
// its own write publish only into the key directory the KeyFile opened,
// though each call resolves the path again (path_resolution(7)): an
// ancestor symlink pointed elsewhere after the read, or the key directory
// made again after the lease check, is ErrKeyFileChanged, nothing is
// written in either directory, and the write goes ahead once the path names
// its directory.
func TestKeyDirSwitched(t *testing.T) {
	for _, start := range []struct {
		name  string
		write func(*KeyFile, context.Context) error
		ready func(t *testing.T, f *KeyFile)
	}{
		{"Rotate", (*KeyFile).Rotate, func(*testing.T, *KeyFile) {}},
		{"Retire", (*KeyFile).Retire, func(t *testing.T, f *KeyFile) {
			if err := f.Rotate(t.Context()); err != nil {
				t.Fatalf("Rotate: %v", err)
			}
		}},
	} {
		t.Run(start.name+" with an ancestor symlink switched after the read", func(t *testing.T) {
			base := privateDir(t)
			for _, d := range []string{"one", "two"} {
				if err := os.MkdirAll(filepath.Join(base, d, "keys"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(base, "link")
			point := func(target string) {
				t.Helper()
				if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(base, target), link); err != nil {
					t.Fatal(err)
				}
			}
			point("one")
			path := filepath.Join(link, "keys", "sealing.key")
			f := createKeyFile(t, path)
			start.ready(t, f)
			ids := f.Sealer().KeyIDs()
			mine := filepath.Join(base, "one", "keys", "sealing.key")
			other := writeKeyFile(t, filepath.Join(base, "two", "keys"), keyFileText(t, "two keys"), 0o600)
			mineBefore, otherBefore := statePath(t, mine), statePath(t, other)
			switched := false
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				file, fi, err := filesafe.OpenRegularInRootNoFollow(root, name)
				if !switched && name == filepath.Base(path) {
					switched = true
					point("two")
				}
				return file, fi, err
			})
			checkErr(t, start.write(f, t.Context()), filepath.Dir(path), []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile})
			checkUnchanged(t, mine, mineBefore)
			checkUnchanged(t, other, otherBefore)
			checkSeals(t, f.Sealer(), ids)
			point("one")
			if err := start.write(f, t.Context()); err != nil {
				t.Fatalf("%s with the symlink pointed back = %v, want nil", start.name, err)
			}
			checkUnchanged(t, other, otherBefore)
		})
		t.Run(start.name+" with the key directory made again after the lease check", func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			path := filepath.Join(dir, "sealing.key")
			f := createKeyFile(t, path)
			start.ready(t, f)
			ids := f.Sealer().KeyIDs()
			data := statePath(t, path).data
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeKeyFile(t, dir, data, 0o600)
			if err := os.WriteFile(path+lockSuffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			before := statePath(t, path)
			// The lease check passed before the directory went.
			stubLeaseCovers(t, func(*filesafe.Lease) (bool, error) { return true, nil })
			checkErr(t, start.write(f, t.Context()), dir, []error{ErrKeyFileChanged}, []error{ErrUnsafeKeyFile})
			checkUnchanged(t, path, before)
			checkSeals(t, f.Sealer(), ids)
		})
	}
}

// TestKeyDirWidenedInLeaseWait checks that OpenKeyFile and Create check the
// key directory again once they hold the lease, since a lease wait has no
// bound (filesafe's AcquireLease polls until ctx ends): a directory opened
// to group is ErrUnsafeKeyFile, and one made again in its place
// (path_resolution(7): the path resolves again) is ErrKeyFileChanged, with
// no key file read or written and no lease held. A directory gone or
// replaced by a file during the directory's open, the wait or the checks
// after it answers for the directory the same way.
func TestKeyDirWidenedInLeaseWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		is     []error
	}{
		{"widened", func(t *testing.T, dir string) {
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Errorf("chmod the key directory: %v", err)
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen}},
		{"made again", func(t *testing.T, dir string) {
			if err := os.Rename(dir, dir+".old"); err != nil {
				t.Errorf("move the key directory: %v", err)
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Errorf("make the key directory again: %v", err)
			}
		}, []error{ErrKeyFileChanged}},
	} {
		during := func(t *testing.T, dir string) {
			stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
				tc.change(t, dir)
				return filesafe.AcquireLease(ctx, lockPath)
			})
		}
		t.Run("OpenKeyFile with the directory "+tc.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			during(t, dir)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, dir, tc.is, []error{ErrKeyFileInUse})
			checkNoLease(t, path)
		})
		t.Run("Create with the directory "+tc.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			path := filepath.Join(dir, "sealing.key")
			f := openKeyless(t, path)
			during(t, dir)
			checkErr(t, f.Create(t.Context()), dir, tc.is, []error{ErrKeyExists, ErrKeyFileInUse})
			checkNoWrite(t, f, path)
			checkNoLease(t, path)
			if _, err := os.Lstat(filepath.Join(dir+".old", "sealing.key")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(the old directory's key file) = %v; want none written", err)
			}
		})
	}
	// The directory moved away during the wait, or a file put in its place
	// or its parent's, leaves no lock path to lease (path_resolution(7):
	// ENOENT, ENOTDIR): ErrKeyFileChanged matching that lookup's error, or
	// ErrUnsafeKeyFile for a file at the directory's path.
	writeEmpty := func(name string) error { return os.WriteFile(name, nil, 0o600) }
	for _, tc := range []struct {
		name  string
		put   func(name string) error
		top   func(dir string) string
		named func(dir, path string) string
		is    []error
		isNot error
	}{
		{
			"moved away", nil, func(dir string) string { return dir }, func(_, path string) string { return path },
			[]error{ErrKeyFileChanged, fs.ErrNotExist},
			ErrUnsafeKeyFile,
		},
		{
			"replaced by a regular file", writeEmpty, func(dir string) string { return dir }, func(dir, _ string) string { return dir },
			[]error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory},
			ErrKeyFileChanged,
		},
		{
			"under a regular file in its parent's place", writeEmpty, filepath.Dir, func(_, path string) string { return path },
			[]error{ErrKeyFileChanged, syscall.ENOTDIR},
			ErrUnsafeKeyFile,
		},
	} {
		// keys makes the parent, and the key directory where made is set.
		keys := func(t *testing.T, made bool) (dir, path string) {
			t.Helper()
			dir = filepath.Join(privateDir(t), "parent", "keys")
			if err := os.Mkdir(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if made {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			return dir, filepath.Join(dir, "sealing.key")
		}
		move := func(t *testing.T, top string) {
			if err := os.Rename(top, top+".away"); err != nil {
				t.Errorf("move the directory: %v", err)
			}
			if tc.put != nil {
				if err := tc.put(top); err != nil {
					t.Errorf("put a file in the directory's place: %v", err)
				}
			}
		}
		during := func(t *testing.T, top string) {
			stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
				move(t, top)
				return filesafe.AcquireLease(ctx, lockPath)
			})
		}
		afterLease := func(t *testing.T, top string) {
			stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
				l, err := filesafe.AcquireLease(ctx, lockPath)
				move(t, top)
				return l, err
			})
		}
		// checkMoved checks that the moved key directory holds only want.
		checkMoved := func(t *testing.T, dir, top string, want ...string) {
			t.Helper()
			entries, err := os.ReadDir(filepath.Join(top+".away", strings.TrimPrefix(dir, top)))
			if err != nil {
				t.Fatalf("ReadDir(the moved directory): %v", err)
			}
			for _, e := range entries {
				if !slices.Contains(want, e.Name()) {
					t.Errorf("%s was made in the moved directory", e.Name())
				}
			}
		}
		t.Run("OpenKeyFile with the directory "+tc.name+" during the wait", func(t *testing.T) {
			dir, path := keys(t, true)
			writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			top := tc.top(dir)
			during(t, top)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyFileInUse})
			checkMoved(t, dir, top, "sealing.key")
		})
		t.Run("OpenKeyFile with the directory "+tc.name+" after the lease", func(t *testing.T) {
			dir, path := keys(t, true)
			writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			top := tc.top(dir)
			afterLease(t, top)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyFileInUse})
			checkMoved(t, dir, top, "sealing.key", "sealing.key"+lockSuffix)
			checkNoLease(t, filepath.Join(top+".away", strings.TrimPrefix(path, top)))
		})
		t.Run("Create with the directory "+tc.name+" after the lease", func(t *testing.T) {
			dir, path := keys(t, false)
			f := openKeyless(t, path)
			top := tc.top(dir)
			afterLease(t, top)
			checkErr(t, f.Create(t.Context()), tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyExists, ErrKeyFileInUse})
			if f.st.src.lease != nil {
				t.Error("the KeyFile holds the lease")
			}
			checkNoKey(t, f.Sealer())
			checkMoved(t, dir, top, "sealing.key"+lockSuffix)
			checkNoLease(t, filepath.Join(top+".away", strings.TrimPrefix(path, top)))
		})
		t.Run("OpenKeyFile with the directory "+tc.name+" after its check", func(t *testing.T) {
			dir, path := keys(t, true)
			writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			top := tc.top(dir)
			moved := false
			stubCheckPrivateDir(t, func(d string) error {
				err := filesafe.CheckPrivateDir(d)
				if !moved {
					moved = true
					move(t, top)
				}
				return err
			})
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyFileInUse})
			checkMoved(t, dir, top, "sealing.key")
		})
		t.Run("Create with the directory "+tc.name+" during the wait", func(t *testing.T) {
			dir, path := keys(t, false)
			f := openKeyless(t, path)
			top := tc.top(dir)
			during(t, top)
			checkErr(t, f.Create(t.Context()), tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyExists, ErrKeyFileInUse})
			if f.st.src.lease != nil {
				t.Error("the KeyFile holds the lease")
			}
			checkNoKey(t, f.Sealer())
			checkMoved(t, dir, top)
		})
		t.Run("Create with the directory "+tc.name+" once made", func(t *testing.T) {
			dir, path := keys(t, false)
			f := openKeyless(t, path)
			top := tc.top(dir)
			stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
				res, err := filesafe.EnsurePrivateDir(d, opts...)
				move(t, top)
				return res, err
			})
			checkErr(t, f.Create(t.Context()), tc.named(dir, path), tc.is, []error{tc.isNot, ErrKeyExists, ErrKeyFileInUse})
			if f.st.src.lease != nil {
				t.Error("the KeyFile holds the lease")
			}
			checkNoKey(t, f.Sealer())
			checkMoved(t, dir, top)
		})
	}
}

// TestKeyDirMoved checks that a write the KeyFile did not install stays its
// own while the key path names no directory (path_resolution(7): ENOENT, or
// ENOTDIR for a file in an ancestor's place), another one, empty or holding
// a lock file (rename(2) and flock(2): the lock moves with the directory),
// or a file: Create, Rotate and Retire answer ErrKeyFileChanged, matching
// the lookup's error, or ErrUnsafeKeyFile for a file or a directory that is
// not private, make or write nothing at the path, and the retry installs
// that write once the directory is back.
func TestKeyDirMoved(t *testing.T) {
	moveAway := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Rename(dir, dir+".away"); err != nil {
			t.Fatal(err)
		}
	}
	// moveBack is a plain rename, which fails while a directory is at the
	// path.
	moveBack := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Rename(dir+".away", dir); err != nil {
			t.Fatal(err)
		}
	}
	emptyDir := func(t *testing.T, dir string) {
		t.Helper()
		moveAway(t, dir)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	emptyDirBack := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(dir); err != nil {
			t.Fatalf("remove the empty directory in the key directory's place: %v", err)
		}
		moveBack(t, dir)
	}
	// lockDir puts a directory holding only an empty lock file, which
	// nothing removes, in the key directory's place.
	lockDir := func(t *testing.T, dir string) {
		t.Helper()
		emptyDir(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "sealing.key"+lockSuffix), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lockDirBack := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, "sealing.key"+lockSuffix)); err != nil {
			t.Fatalf("remove the lock file in the key directory's place: %v", err)
		}
		emptyDirBack(t, dir)
	}
	openDir := func(t *testing.T, dir string) {
		t.Helper()
		emptyDir(t, dir)
		if err := os.Chmod(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	fileAt := func(t *testing.T, dir string) {
		t.Helper()
		moveAway(t, dir)
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fileAtBack := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(dir); err != nil {
			t.Fatalf("remove the file in the directory's place: %v", err)
		}
		moveBack(t, dir)
	}
	self := func(dir string) string { return dir }
	// keyDir is a key directory below a private parent a row can move.
	keyDir := func(t *testing.T) string {
		t.Helper()
		parent := filepath.Join(privateDir(t), "parent")
		if err := os.Mkdir(parent, 0o700); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(parent, "keys")
	}
	// movedPath is where path is once top, its directory or the parent,
	// moved away.
	movedPath := func(t *testing.T, top, path string) string {
		t.Helper()
		rel, err := filepath.Rel(top, path)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(top+".away", rel)
	}
	// What a call answers while the path names a row's away: a file at the
	// key directory's path is refused before any move is read.
	var (
		gone    = []error{ErrKeyFileChanged, fs.ErrNotExist}
		other   = []error{ErrKeyFileChanged}
		refused = []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}
		open    = []error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen}
		notDir  = []error{ErrKeyFileChanged, syscall.ENOTDIR}
	)
	// answers is is and the answers a call must not give beside it.
	answers := func(is []error) ([]error, []error) {
		var not []error
		for _, e := range []error{ErrKeyFileChanged, ErrUnsafeKeyFile, ErrNotDurable, ErrKeyExists} {
			if !slices.Contains(is, e) {
				not = append(not, e)
			}
		}
		return is, not
	}
	namesPath := func(_, path string) string { return path }
	namesDir := func(dir, _ string) string { return dir }
	// dirState is statePath of a directory and of each of its entries.
	type dirState struct {
		entries map[string]pathState
		self    pathState
	}
	stateDir := func(t *testing.T, dir string) dirState {
		t.Helper()
		s := dirState{self: statePath(t, dir)}
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return s
		}
		names, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		s.entries = make(map[string]pathState, len(names))
		for _, e := range names {
			s.entries[e.Name()] = statePath(t, filepath.Join(dir, e.Name()))
		}
		return s
	}
	// checkNothingMade checks that what the move left at dir is unchanged:
	// nothing, the same file, or the same directory holding the same
	// entries.
	checkNothingMade := func(t *testing.T, dir string, before dirState) {
		t.Helper()
		after := stateDir(t, dir)
		checkUnchanged(t, dir, before.self)
		for name := range after.entries {
			if _, ok := before.entries[name]; !ok {
				t.Errorf("%s was made in the directory at the key path", name)
			}
		}
		for name, s := range before.entries {
			checkUnchanged(t, filepath.Join(dir, name), s)
		}
	}
	// Each row moves top, the key directory or its parent, and puts
	// something in its place.
	aways := []struct {
		name  string
		move  func(t *testing.T, dir string)
		back  func(t *testing.T, dir string)
		named func(dir, path string) string
		top   func(dir string) string
		is    []error
	}{
		{"no directory", moveAway, moveBack, namesPath, self, gone},
		{"an empty directory", emptyDir, emptyDirBack, namesDir, self, other},
		{"a directory holding a lock file", lockDir, lockDirBack, namesDir, self, other},
		{"a directory open to group", openDir, emptyDirBack, namesDir, self, open},
		{"a regular file", fileAt, fileAtBack, namesDir, self, refused},
		{"a regular file in its parent's place", fileAt, fileAtBack, namesPath, filepath.Dir, notDir},
	}
	for _, away := range aways {
		t.Run("Retire and Rotate after Rotate, with the path naming "+away.name, func(t *testing.T) {
			dir := keyDir(t)
			path := filepath.Join(dir, "sealing.key")
			top := away.top(dir)
			moved := movedPath(t, top, path)
			f := createKeyFile(t, path)
			ids := f.Sealer().KeyIDs()
			on := notDurable(t)
			if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Rotate = %v, want ErrNotDurable", err)
			}
			*on = false
			away.move(t, top)
			before, atTop := statePath(t, moved), stateDir(t, top)
			is, isNot := answers(away.is)
			for _, w := range []struct {
				name  string
				write func(context.Context) error
			}{{"Retire", f.Retire}, {"Rotate", f.Rotate}} {
				t.Run(w.name, func(t *testing.T) {
					checkErr(t, w.write(t.Context()), away.named(dir, path), is, isNot)
				})
			}
			checkUnchanged(t, moved, before)
			checkNothingMade(t, top, atTop)
			checkSeals(t, f.Sealer(), ids)
			checkLeaseHeld(t, moved)
			away.back(t, top)
			checkRotateRetry(t, f, path, ids)
		})
	}
	// A read of the moved file that refuses its mode cannot show it gone,
	// so the KeyFile keeps its write through it.
	t.Run("Retire after Rotate, with the path naming no directory and its file's mode widened", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		moved := filepath.Join(dir+".away", "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := notDurable(t)
		if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		moveAway(t, dir)
		if err := os.Chmod(moved, 0o640); err != nil {
			t.Fatal(err)
		}
		checkErr(t, f.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		checkLeaseHeld(t, moved)
		if err := os.Chmod(moved, 0o600); err != nil {
			t.Fatal(err)
		}
		moveBack(t, dir)
		checkRotateRetry(t, f, path, ids)
	})
	// While the path names no directory, a Create retry makes none, so the
	// moved directory can be renamed back: os.Rename refuses a directory at
	// the target, and mv(1) without -T moves the directory into it.
	for _, away := range []struct {
		name  string
		move  func(t *testing.T, dir string) (restore func())
		back  func(t *testing.T, dir string)
		named func(dir, path string) string
		top   func(dir string) string
		is    []error
	}{
		{"no directory", func(t *testing.T, dir string) func() {
			moveAway(t, dir)
			return func() {}
		}, moveBack, namesPath, self, gone},
		// A read of the moved file that refuses its mode cannot show it
		// gone, as on the unmoved path (the Create godoc), so the KeyFile
		// keeps its write.
		{"no directory, its write's mode widened", func(t *testing.T, dir string) func() {
			moveAway(t, dir)
			moved := filepath.Join(dir+".away", "sealing.key")
			if err := os.Chmod(moved, 0o640); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Chmod(moved, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}, moveBack, namesPath, self, gone},
		{"an empty directory", func(t *testing.T, dir string) func() {
			emptyDir(t, dir)
			return func() {}
		}, emptyDirBack, namesDir, self, other},
		{"a directory holding a lock file", func(t *testing.T, dir string) func() {
			lockDir(t, dir)
			return func() {}
		}, lockDirBack, namesDir, self, other},
		{"a directory open to group", func(t *testing.T, dir string) func() {
			openDir(t, dir)
			return func() {}
		}, emptyDirBack, namesDir, self, open},
		{"a regular file", func(t *testing.T, dir string) func() {
			fileAt(t, dir)
			return func() {}
		}, fileAtBack, namesDir, self, refused},
		{"a regular file in its parent's place", func(t *testing.T, dir string) func() {
			fileAt(t, dir)
			return func() {}
		}, fileAtBack, namesPath, filepath.Dir, notDir},
	} {
		t.Run("Create retried with the path naming "+away.name, func(t *testing.T) {
			dir := keyDir(t)
			path := filepath.Join(dir, "sealing.key")
			top := away.top(dir)
			moved := movedPath(t, top, path)
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			restore := away.move(t, top)
			before, atTop := statePath(t, moved), stateDir(t, top)
			is, isNot := answers(away.is)
			checkErr(t, f.Create(t.Context()), away.named(dir, path), is, isNot)
			checkUnchanged(t, moved, before)
			checkNothingMade(t, top, atTop)
			checkNoKey(t, f.Sealer())
			checkLeaseHeld(t, moved)
			restore()
			away.back(t, top)
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create with the directory back = %v, want nil over its own write", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		})
	}
	// A copy of the installed file put back is another file than either
	// one the KeyFile knows (stat(2) st_ino), so once the directory is
	// back Retire answers ErrKeyFileChanged over it and writes nothing.
	t.Run("Retire after Rotate, with a copy of the installed file put back and the path naming no directory", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		installed := statePath(t, path).data
		holdOpen(t, path)
		on := notDurable(t)
		if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		if _, err := filesafe.WriteFile(t.Context(), path, []byte(installed), filesafe.WithMode(0o600)); err != nil {
			t.Fatalf("put the installed file back: %v", err)
		}
		moveAway(t, dir)
		checkErr(t, f.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		moveBack(t, dir)
		before := statePath(t, path)
		w := logWrites(t)
		checkErr(t, f.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		if n := len(w.writes("sealing.key")); n != 0 {
			t.Errorf("Retire wrote the key file %d times, want none", n)
		}
		checkUnchanged(t, path, before)
		checkSeals(t, f.Sealer(), ids)
	})
	// A KeyFile writes only through the directory it opened, so while the
	// path names another, whatever the moved directory holds, Create
	// answers ErrKeyFileChanged, keeps the lease and makes no key in the
	// directory the path names. Once the directory is back, a removed write
	// is the absence before it, so the retry creates a key, and another key
	// file is ErrKeyFileChanged and ErrKeyExists, the lease given up. A copy
	// of the written file put back is another file than the one written
	// (stat(2) st_ino), so Retire answers ErrKeyFileChanged over it.
	for _, gone := range []struct {
		name   string
		change func(t *testing.T, moved string)
		// retried checks Create's answer once the directory is back.
		retried func(t *testing.T, f *KeyFile, path string, err error)
	}{
		{"its write removed", func(t *testing.T, moved string) {
			if err := os.Remove(moved); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, f *KeyFile, path string, err error) {
			if err != nil {
				t.Fatalf("Create with the directory back = %v, want a new key", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		}},
		{"another key file in place of its write", func(t *testing.T, moved string) {
			if _, err := filesafe.WriteFile(t.Context(), moved, []byte(keyFileText(t, "two keys")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}, func(t *testing.T, f *KeyFile, path string, err error) {
			checkErr(t, err, path, []error{ErrKeyFileChanged, ErrKeyExists}, []error{ErrNotDurable})
			checkNoKey(t, f.Sealer())
			checkNoLease(t, path)
		}},
	} {
		t.Run("Create retried with its directory moved away and "+gone.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			path := filepath.Join(dir, "sealing.key")
			moved := filepath.Join(dir+".away", "sealing.key")
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			moveAway(t, dir)
			gone.change(t, moved)
			checkErr(t, f.Create(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrKeyExists, ErrNotDurable})
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(the key path's directory) = %v; want none made", err)
			}
			checkNoKey(t, f.Sealer())
			checkLeaseHeld(t, moved)
			moveBack(t, dir)
			gone.retried(t, f, path, f.Create(t.Context()))
		})
		for _, away := range aways {
			t.Run("Retire after Rotate, with the path naming "+away.name+" and "+gone.name, func(t *testing.T) {
				dir := keyDir(t)
				path := filepath.Join(dir, "sealing.key")
				top := away.top(dir)
				moved := movedPath(t, top, path)
				f := createKeyFile(t, path)
				ids := f.Sealer().KeyIDs()
				on := notDurable(t)
				if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
					t.Fatalf("Rotate = %v, want ErrNotDurable", err)
				}
				*on = false
				written := statePath(t, path).data
				holdOpen(t, path)
				away.move(t, top)
				gone.change(t, moved)
				is, isNot := answers(away.is)
				checkErr(t, f.Retire(t.Context()), away.named(dir, path), is, isNot)
				if _, err := filesafe.WriteFile(t.Context(), moved, []byte(written), filesafe.WithMode(0o600)); err != nil {
					t.Fatalf("put a copy of the written file back: %v", err)
				}
				away.back(t, top)
				checkErr(t, f.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
				checkSeals(t, f.Sealer(), ids)
			})
		}
	}
}

// TestKeyFileCopy checks a KeyFile copied by value, which its godoc says not
// to do and go vet's copylocks flags: the copy shares the original's state,
// so after the original's Create wrote a file it could not install, the
// copy's Create installs that file, the lease stays held throughout, and
// both hand out a Sealer of the installed key. The copy is made through
// reflect, which vet does not see.
func TestKeyFileCopy(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := openKeyless(t, path)
	g := new(KeyFile)
	reflect.ValueOf(g).Elem().Set(reflect.ValueOf(f).Elem())
	t.Cleanup(func() { _ = g.Close() })
	on := notDurable(t)
	if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("Create = %v, want ErrNotDurable", err)
	}
	*on = false
	if err := g.Create(t.Context()); err != nil {
		t.Errorf("the copy's Create = %v, want nil over the original's write", err)
	}
	checkInUse(t, path)
	want := lineIDs(readKeyLines(t, path))
	checkSeals(t, f.Sealer(), want)
	checkSeals(t, g.Sealer(), want)
}

// TestSealExpiryAcrossRotate checks docs/key-file.md's wait before Retire:
// a value Seal makes under a key expires no later than the moment Rotate
// replaced that key plus its ttl, also when Seal loaded the key before
// Rotate and finished after it, since Seal reads the clock before the keys.
// The clock is testing/synctest's, advanced 10 s inside Seal's load.
func TestSealExpiryAcrossRotate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			purpose Purpose = "example/expiry"
			ttl             = time.Minute
		)
		f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
		s := f.Sealer()
		var rotated time.Time
		old := loadSealRing
		loadSealRing = func(s *Sealer) *ring {
			r := old(s)
			if rotated.IsZero() {
				if err := f.Rotate(t.Context()); err != nil {
					t.Errorf("Rotate: %v", err)
				}
				rotated = time.Now()
				time.Sleep(10 * time.Second)
			}
			return r
		}
		t.Cleanup(func() { loadSealRing = old })
		v, err := s.Seal(purpose, []byte("x"), ttl)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		if _, cur, err := s.Open(purpose, v); err != nil || cur {
			t.Errorf("Open after Rotate = %v, %v; want the value open under the previous key", cur, err)
		}
		time.Sleep(time.Until(rotated.Add(ttl)))
		if _, _, err := s.Open(purpose, v); !errors.Is(err, ErrExpired) {
			t.Errorf("Open at the rotation plus the ttl = %v, want ErrExpired", err)
		}
	})
}

// TestNotDurable checks the ErrNotDurable godoc through the writeFile seam,
// whose write reaches the path and answers Durable false (filesafe's Result
// docs: "False means the data is present at Path but may not survive";
// filesafe's docs/durability.md: a caller treats it "as a failure to act on, by
// retrying or alerting"): nothing is installed, the lease is kept so no
// other KeyFile opens the file, a retry writes that file again and installs
// it, and only that file: any other at the path is ErrKeyFileChanged, from
// Create matching ErrKeyExists too.
func TestNotDurable(t *testing.T) {
	t.Run("Create", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		for _, try := range []string{"first", "retry"} {
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("%s Create = %v, want ErrNotDurable", try, err)
			}
			if got := len(readKeyLines(t, path)); got != 1 {
				t.Errorf("%s: the path holds %d keys, want the new key file's 1", try, got)
			}
			checkNoKey(t, f.Sealer())
			checkInUse(t, path)
		}
		*on = false
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create once durable = %v, want nil over its own write", err)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
	t.Run("Rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		old := mustSeal(t, kinds[1], f.Sealer(), "example/durable", []byte("x"))
		on := notDurable(t)
		var uninstalled KeyIDs
		for _, try := range []string{"first", "retry"} {
			if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("%s Rotate = %v, want ErrNotDurable", try, err)
			}
			uninstalled = lineIDs(readKeyLines(t, path))
			if uninstalled.Previous != ids.Current || uninstalled.Current == ids.Current {
				t.Errorf("%s: the path holds %+v, want a new key over %s", try, uninstalled, ids.Current)
			}
			checkSeals(t, f.Sealer(), ids)
			if _, cur, err := f.Sealer().OpenAtRest("example/durable", old); err != nil || !cur {
				t.Errorf("%s: the old value = %v, %v; want it current", try, cur, err)
			}
		}
		before := statePath(t, path)
		if err := f.Create(t.Context()); !errors.Is(err, ErrKeyExists) {
			t.Errorf("Create on the KeyFile holding a key = %v, want ErrKeyExists over its uninstalled write too", err)
		}
		checkUnchanged(t, path, before)
		*on = false
		if err := f.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate once durable: %v", err)
		}
		if got := f.Sealer().KeyIDs(); got != uninstalled || got != lineIDs(readKeyLines(t, path)) {
			t.Errorf("KeyIDs after the retry = %+v; want the uninstalled %+v, written again and installed", got, uninstalled)
		}
	})
	t.Run("Retire", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		old := mustSeal(t, kinds[1], f.Sealer(), "example/durable", []byte("x"))
		if err := f.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate: %v", err)
		}
		ids := f.Sealer().KeyIDs()
		on := notDurable(t)
		if err := f.Retire(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Retire = %v, want ErrNotDurable", err)
		}
		if got := lineIDs(readKeyLines(t, path)); got != (KeyIDs{Current: ids.Current}) {
			t.Errorf("the path holds %+v, want the current key alone", got)
		}
		if got := f.Sealer().KeyIDs(); got != ids {
			t.Errorf("KeyIDs = %+v, want %+v kept", got, ids)
		}
		if _, cur, err := f.Sealer().OpenAtRest("example/durable", old); err != nil || cur {
			t.Errorf("the previous key's value = %v, %v; want it open, not current", cur, err)
		}
		*on = false
		// Retire's write is unproven at the path, so another call answers
		// ErrNotDurable and writes nothing: the retry is Retire's.
		before := statePath(t, path)
		checkErr(t, f.Rotate(t.Context()), path, []error{ErrNotDurable}, []error{ErrRotationPending})
		checkUnchanged(t, path, before)
		if err := f.Retire(t.Context()); err != nil {
			t.Fatalf("Retire once durable: %v", err)
		}
		checkSeals(t, f.Sealer(), KeyIDs{Current: ids.Current})
	})
	// f knows the one file it wrote, so a file shown to be another drops
	// that write and the lease (the Create and ErrKeyExists godocs): a key
	// file holding other keys, a file this release does not read, one
	// another user could read or replace holding other keys, a copy of f's
	// file on another inode, a final symlink and a directory (open(2)
	// O_NOFOLLOW: ELOOP). A later Create never writes over it.
	for _, tc := range []struct {
		name  string
		place func(t *testing.T, path string)
		is    []error
	}{
		{"another key file", func(t *testing.T, path string) {
			if _, err := filesafe.WriteFile(t.Context(), path, []byte(keyFileText(t, "one key")), filesafe.WithMode(0o600)); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}, nil},
		{"a file this release does not read", func(t *testing.T, path string) {
			writeKeyFile(t, filepath.Dir(path), "", 0o600)
		}, []error{ErrKeyFileFormat}},
		{"a file open to group", func(t *testing.T, path string) {
			writeKeyFile(t, filepath.Dir(path), keyFileText(t, "one key"), 0o640)
		}, []error{ErrUnsafeKeyFile}},
		{"a symlink", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "elsewhere.key")
			if err := os.WriteFile(target, []byte(keyFileText(t, "one key")), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrSymlinkTarget}},
		{"a directory", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotRegular}},
		{"a copy of it at mode 0700", func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tmp := path + ".copy"
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(tmp, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
		}, []error{ErrUnsafeKeyFile}},
	} {
		t.Run(tc.name+" over the uninstalled write", func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			tc.place(t, path)
			before := statePath(t, path)
			is := append([]error{ErrKeyFileChanged, ErrKeyExists}, tc.is...)
			checkErr(t, f.Create(t.Context()), path, is, nil)
			checkUnchanged(t, path, before)
			if f.st.src.lease != nil {
				t.Error("the KeyFile holds the lease after ErrKeyExists")
			}
			checkNoLease(t, path)
			checkErr(t, f.Create(t.Context()), path, append([]error{ErrKeyExists}, tc.is...), nil)
			checkUnchanged(t, path, before)
			checkNoKey(t, f.Sealer())
		})
	}
	// A lock file made again at the path is one another KeyFile can lease
	// (flock(2) locks an open file), so f's lease and write go: f cannot
	// show that no other holder served its file, and Create answers
	// ErrKeyExists over it.
	t.Run("another lock file beside the uninstalled write", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		if err := os.Remove(path + lockSuffix); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+lockSuffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), path, []error{ErrKeyExists}, []error{ErrKeyFileChanged, ErrNotDurable})
		checkUnchanged(t, path, before)
		checkNoLease(t, path)
		checkNoKey(t, f.Sealer())
	})
	t.Run("adopted after Close", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		*on = false
		if got, want := openKeyFile(t, path).Sealer().KeyIDs(), lineIDs(readKeyLines(t, path)); got != want {
			t.Errorf("a new OpenKeyFile's KeyIDs = %+v, want the file's %+v", got, want)
		}
	})
	// A retry whose read cannot tell what is at the path keeps the lease
	// and its write, as age-keygen's O_EXCL open answers its own error,
	// never "exists", for an open that failed otherwise.
	for _, tc := range []struct {
		name  string
		retry func(t *testing.T) (context.Context, error)
	}{
		{"a done context", func(t *testing.T) (context.Context, error) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return ctx, context.Canceled
		}},
		{"a failing open", func(t *testing.T) (context.Context, error) {
			failing := true
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				if failing {
					failing = false
					return nil, nil, openRefused(name, syscall.EIO)
				}
				return filesafe.OpenRegularInRootNoFollow(root, name)
			})
			return t.Context(), syscall.EIO
		}},
		// This user's own file, refused (open(2) EACCES), shows no other
		// owner: the refusal is the open's, as TestUnsafeKeyFile pins.
		{"a refused open of its own file", func(t *testing.T) (context.Context, error) {
			failing := true
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				if failing {
					failing = false
					return nil, nil, openRefused(name, syscall.EACCES)
				}
				return filesafe.OpenRegularInRootNoFollow(root, name)
			})
			return t.Context(), fs.ErrPermission
		}},
	} {
		t.Run("Create retried with "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			before := statePath(t, path)
			ctx, want := tc.retry(t)
			checkErr(t, f.Create(ctx), path, []error{want}, []error{ErrKeyExists})
			checkUnchanged(t, path, before)
			checkInUse(t, path)
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create once the read is healthy = %v, want nil over its own write", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		})
	}
	// A retry that finds f's own file, the same inode with the same keys,
	// refused for its mode or owner alone keeps the lease and its write:
	// metadata is no evidence of another file, and a person can repair it.
	// Its answer is the refusal, and once repaired a retry installs it.
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, path string) (repair func())
		is     []error
	}{
		{"its mode widened", func(t *testing.T, path string) func() {
			if err := os.Chmod(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Chmod(path, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}, []error{ErrUnsafeKeyFile}},
		{"its owner another user, unreadable", func(t *testing.T, path string) func() {
			foreign := true
			oldEUID := geteuid
			geteuid = func() int {
				if foreign {
					return os.Geteuid() + 1
				}
				return os.Geteuid()
			}
			t.Cleanup(func() { geteuid = oldEUID })
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				if foreign && name == filepath.Base(path) {
					return nil, nil, openRefused(name, syscall.EACCES)
				}
				return filesafe.OpenRegularInRootNoFollow(root, name)
			})
			return func() { foreign = false }
		}, []error{ErrUnsafeKeyFile, fs.ErrPermission}},
	} {
		t.Run("Create retried with "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			before := statePath(t, path)
			repair := tc.change(t, path)
			checkErr(t, f.Create(t.Context()), path, tc.is, []error{ErrKeyExists})
			checkInUse(t, path)
			repair()
			checkUnchanged(t, path, before)
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create once repaired = %v, want nil over its own write", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		})
	}
	// A retry whose read ends before the size its open reported cannot tell
	// what is at the path (TestKeyFileShrunk), so it keeps the lease and its
	// write, at a line boundary and within a line.
	for _, tc := range []struct {
		name string
		cut  func(data string) int
	}{
		{"at a line boundary", func(data string) int { return strings.Index(data, "\n") + 1 }},
		{"within a line", func(data string) int { return strings.Index(data, "\n") + 20 }},
	} {
		t.Run("Create retried with its read cut short "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := openKeyless(t, path)
			on := notDurable(t)
			if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Create = %v, want ErrNotDurable", err)
			}
			*on = false
			data := statePath(t, path).data
			resizeAfterOpen(t, path, tc.cut(data))
			checkErr(t, f.Create(t.Context()), path, []error{io.ErrUnexpectedEOF}, []error{ErrKeyExists, ErrKeyFileFormat})
			checkInUse(t, path)
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create with the file whole again = %v, want nil over its own write", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		})
	}
	// A key directory replaced by a file during a retry's read (lstat(2):
	// the path names a regular file) is refused like a key directory that
	// is not one, filesafe.ErrNotDirectory, and the retry keeps the lease
	// and its write, so once the directory is back it installs that write.
	t.Run("Create retried with its key directory replaced by a file during the read", func(t *testing.T) {
		dir := filepath.Join(privateDir(t), "keys")
		path := filepath.Join(dir, "sealing.key")
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		written := lineIDs(readKeyLines(t, path))
		before := statePath(t, path)
		moved := dir + ".moved"
		failing := true
		stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
			if !failing || name != filepath.Base(path) {
				return filesafe.OpenRegularInRootNoFollow(root, name)
			}
			failing = false
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return nil, nil, openRefused(name, syscall.EIO)
		})
		checkErr(t, f.Create(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotDirectory}, []error{ErrKeyExists, ErrKeyFileChanged})
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(moved, dir); err != nil {
			t.Fatal(err)
		}
		checkUnchanged(t, path, before)
		checkInUse(t, path)
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create with the directory back = %v, want nil over its own write", err)
		}
		checkSeals(t, f.Sealer(), written)
	})
	// Retire with one key installed and a Rotate's uninstalled file at the
	// path, whose previous key a reopen adopts, cannot answer that no
	// previous key is held: Tink's keyset.Manager answers an error, never
	// success, for a change it did not make.
	t.Run("Retire after Rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := notDurable(t)
		if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		uninstalled := lineIDs(readKeyLines(t, path))
		before := statePath(t, path)
		for _, try := range []string{"first", "second"} {
			if err := f.Retire(t.Context()); !errors.Is(err, ErrNotDurable) || !strings.Contains(fmt.Sprint(err), path) {
				t.Errorf("%s Retire = %v, want ErrNotDurable naming %s", try, err, path)
			}
		}
		checkUnchanged(t, path, before)
		checkSeals(t, f.Sealer(), ids)
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if got := openKeyFile(t, path).Sealer().KeyIDs(); got != uninstalled || got.Previous != ids.Current {
			t.Errorf("a new OpenKeyFile's KeyIDs = %+v, want the uninstalled %+v over %s", got, uninstalled, ids.Current)
		}
	})
	// A copy of the installed file put back by a person is another file than
	// the installed one (stat(2) st_ino), so Retire answers
	// ErrKeyFileChanged over it and writes nothing.
	t.Run("Retire with a copy of the installed file put back", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		installed := statePath(t, path).data
		holdOpen(t, path)
		on := notDurable(t)
		if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		if _, err := filesafe.WriteFile(t.Context(), path, []byte(installed), filesafe.WithMode(0o600)); err != nil {
			t.Fatalf("put the installed file back: %v", err)
		}
		before := statePath(t, path)
		checkErr(t, f.Retire(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrNotDurable})
		checkUnchanged(t, path, before)
		checkSeals(t, f.Sealer(), ids)
	})
	t.Run("Rotate retried after Retire refused", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		ids := f.Sealer().KeyIDs()
		on := notDurable(t)
		if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Rotate = %v, want ErrNotDurable", err)
		}
		*on = false
		checkRotateRetry(t, f, path, ids)
	})
	// After a non-durable Rotate, a Retire or Rotate whose lease, directory
	// or file check is refused or cannot tell writes nothing and answers that
	// error, never ErrKeyFileChanged (the Rotate and Retire godocs). The lease
	// and the write are kept, so once the check passes Retire answers
	// ErrNotDurable and Rotate writes.
	for _, tc := range []struct {
		name string
		fail func(t *testing.T, path string) (ctx context.Context, named string, restore func())
		is   []error
	}{
		{"the key directory open to group", func(t *testing.T, path string) (context.Context, string, func()) {
			dir := filepath.Dir(path)
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			return t.Context(), dir, func() {
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}, []error{ErrUnsafeKeyFile, filesafe.ErrModeTooOpen}},
		{"the directory check failing", func(t *testing.T, path string) (context.Context, string, func()) {
			dir := filepath.Dir(path)
			failing := true
			stubCheckPrivateDir(t, func(d string) error {
				if failing && d == dir {
					return &fs.PathError{Op: "open", Path: d, Err: syscall.EIO}
				}
				return filesafe.CheckPrivateDir(d)
			})
			return t.Context(), dir, func() { failing = false }
		}, []error{syscall.EIO}},
		{"the lease lookup failing", func(t *testing.T, path string) (context.Context, string, func()) {
			failing := true
			stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
				if failing {
					return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EIO}
				}
				return l.Covers()
			})
			return t.Context(), path + lockSuffix, func() { failing = false }
		}, []error{syscall.EIO}},
		// The lock file lookup refused (lstat(2) EACCES) in a key directory
		// another user owns at 0700 is that directory's refusal, as
		// TestForeignKeyDirTaken shows for a real one.
		{"the lease lookup refused in another user's directory", func(t *testing.T, path string) (context.Context, string, func()) {
			dir := filepath.Dir(path)
			foreign := true
			stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
				if foreign {
					return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EACCES}
				}
				return l.Covers()
			})
			stubCheckPrivateDir(t, func(d string) error {
				if foreign && d == dir {
					return fmt.Errorf("%w: %w", &filesafe.NotOwnedError{Name: d, Owner: -1, EUID: int64(os.Geteuid())},
						&fs.PathError{Op: "open", Path: d, Err: syscall.EACCES})
				}
				return filesafe.CheckPrivateDir(d)
			})
			return t.Context(), dir, func() { foreign = false }
		}, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}},
		{"the key file's open failing", func(t *testing.T, path string) (context.Context, string, func()) {
			failing := true
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				if failing && name == filepath.Base(path) {
					return nil, nil, openRefused(name, syscall.EIO)
				}
				return filesafe.OpenRegularInRootNoFollow(root, name)
			})
			return t.Context(), path, func() { failing = false }
		}, []error{syscall.EIO}},
		{"a done context", func(t *testing.T, path string) (context.Context, string, func()) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return ctx, path, func() {}
		}, []error{context.Canceled}},
	} {
		t.Run("Retire and Rotate after Rotate, with "+tc.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "keys", "sealing.key")
			f := createKeyFile(t, path)
			ids := f.Sealer().KeyIDs()
			on := notDurable(t)
			if err := f.Rotate(t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("Rotate = %v, want ErrNotDurable", err)
			}
			*on = false
			before := statePath(t, path)
			ctx, named, restore := tc.fail(t, path)
			for _, w := range []struct {
				name  string
				write func(context.Context) error
			}{{"Retire", f.Retire}, {"Rotate", f.Rotate}} {
				t.Run(w.name, func(t *testing.T) {
					checkErr(t, w.write(ctx), named, tc.is, []error{ErrKeyFileChanged})
				})
			}
			checkUnchanged(t, path, before)
			checkSeals(t, f.Sealer(), ids)
			restore()
			checkInUse(t, path)
			checkRotateRetry(t, f, path, ids)
		})
	}
	// A retry writes f's uninstalled file again; that write failing before
	// its rename leaves the file at the path (filesafe's WriteError: the
	// data did not reach the final path), unproven, so the retry answers
	// ErrNotDurable wrapping write(2)'s ENOSPC and keeps the lease; a later
	// retry installs the file.
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, path string) *KeyFile
		write func(*KeyFile, context.Context) error
		after func(t *testing.T, f *KeyFile, path string, ids KeyIDs)
	}{
		{"Create", openKeyless, (*KeyFile).Create, func(t *testing.T, f *KeyFile, path string, _ KeyIDs) {
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create over its own write = %v, want nil", err)
			}
			checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
		}},
		{"Rotate", createKeyFile, (*KeyFile).Rotate, checkRotateRetry},
		{"Retire", func(t *testing.T, path string) *KeyFile {
			f := createKeyFile(t, path)
			if err := f.Rotate(t.Context()); err != nil {
				t.Fatalf("Rotate: %v", err)
			}
			return f
		}, (*KeyFile).Retire, func(t *testing.T, f *KeyFile, _ string, ids KeyIDs) {
			if err := f.Retire(t.Context()); err != nil {
				t.Fatalf("Retire over its own write = %v, want nil", err)
			}
			checkSeals(t, f.Sealer(), KeyIDs{Current: ids.Current})
		}},
	} {
		t.Run(tc.name+" retried with its write failing", func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := tc.start(t, path)
			ids := f.Sealer().KeyIDs()
			on := notDurable(t)
			if err := tc.write(f, t.Context()); !errors.Is(err, ErrNotDurable) {
				t.Fatalf("%s = %v, want ErrNotDurable", tc.name, err)
			}
			*on = false
			before := statePath(t, path)
			failing := true
			stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
				if failing && name == filepath.Base(path) {
					return filesafe.Result{}, &filesafe.WriteError{Phase: filesafe.PhaseTempWrite, Err: syscall.ENOSPC}
				}
				return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			})
			checkErr(t, tc.write(f, t.Context()), path, []error{ErrNotDurable, syscall.ENOSPC}, []error{ErrKeyExists, ErrKeyFileChanged})
			checkUnchanged(t, path, before)
			if got := f.Sealer().KeyIDs(); got != ids {
				t.Errorf("KeyIDs = %+v, want %+v kept", got, ids)
			}
			checkInUse(t, path)
			failing = false
			tc.after(t, f, path, ids)
		})
	}
}

// checkRotateRetry checks a KeyFile holding the one key ids names, with its
// uninstalled Rotate at path: Retire answers ErrNotDurable, a Rotate installs
// that write's new key over ids.Current, and Retire then installs that key
// alone.
func checkRotateRetry(t *testing.T, f *KeyFile, path string, ids KeyIDs) {
	t.Helper()
	if err := f.Retire(t.Context()); !errors.Is(err, ErrNotDurable) {
		t.Errorf("Retire over the uninstalled Rotate = %v, want ErrNotDurable", err)
	}
	if err := f.Rotate(t.Context()); err != nil {
		t.Fatalf("Rotate over its own write = %v, want nil", err)
	}
	rotated := f.Sealer().KeyIDs()
	if rotated.Previous != ids.Current || rotated != lineIDs(readKeyLines(t, path)) {
		t.Errorf("KeyIDs after Rotate = %+v, want the file's new key over %s", rotated, ids.Current)
	}
	if err := f.Retire(t.Context()); err != nil {
		t.Fatalf("Retire after the durable Rotate: %v", err)
	}
	checkSeals(t, f.Sealer(), KeyIDs{Current: rotated.Current})
}

// TestCloseDuringWrite checks the Close godoc: it waits for a key-file write
// already running, and the write cannot install its ring after Close; a
// Create waiting for another holder's lease stops at once, without one of
// AcquireLease's 50 ms polls passing on the synctest bubble's clock; and a
// call that has not begun its write, before or after its lease, answers
// fs.ErrClosed, writing nothing, never waiting for a lease, and holding
// none it took.
func TestCloseDuringWrite(t *testing.T) {
	t.Run("a write running", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		old := f.Sealer().KeyIDs().Current
		entered, release := make(chan struct{}), make(chan struct{})
		stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
			if name == filepath.Base(path) {
				close(entered)
				<-release
			}
			return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		})
		rotated := make(chan error, 1)
		go func() { rotated <- f.Rotate(t.Context()) }()
		<-entered
		closed := make(chan error, 1)
		go func() { closed <- f.Close() }()
		select {
		case err := <-closed:
			t.Errorf("Close returned while the write ran: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		if err := <-rotated; err != nil {
			t.Errorf("Rotate = %v, want nil", err)
		}
		if err := <-closed; err != nil {
			t.Errorf("Close = %v, want nil", err)
		}
		checkNoKey(t, f.Sealer())
		if got := lineIDs(readKeyLines(t, path)); got.Previous != old {
			t.Errorf("the path holds %+v, want the rotated file over %s", got, old)
		}
		checkNoLease(t, path)
		checkClosedWrites(t, f)
	})
	t.Run("a lease wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			waiter := openKeyless(t, path)
			createKeyFile(t, path)
			created := make(chan error, 1)
			go func() { created <- waiter.Create(context.Background()) }()
			synctest.Wait()
			start := time.Now()
			closed := make(chan error, 1)
			go func() { closed <- waiter.Close() }()
			checkErr(t, <-created, path, []error{fs.ErrClosed}, []error{ErrKeyFileInUse})
			if err := <-closed; err != nil {
				t.Errorf("Close = %v, want nil", err)
			}
			if waited := time.Since(start); waited >= 50*time.Millisecond {
				t.Errorf("Close and the Create took %v, one 50 ms poll or more", waited)
			}
			if waiter.st.src.lease != nil {
				t.Error("the closed KeyFile holds the lease")
			}
			checkInUse(t, path)
		})
	})
	t.Run("before the lease", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		holder, err := filesafe.TryLease(path + lockSuffix)
		if err != nil {
			t.Fatalf("TryLease: %v", err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		blocked := true
		stubEnsurePrivateDir(t, func(dir string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			if blocked {
				blocked = false
				close(entered)
				<-release
			}
			return filesafe.EnsurePrivateDir(dir, opts...)
		})
		created := make(chan error, 1)
		go func() { created <- f.Create(t.Context()) }()
		<-entered
		closed := make(chan error, 1)
		go func() { closed <- f.Close() }()
		<-f.st.closing
		close(release)
		select {
		case err := <-created:
			checkErr(t, err, path, []error{fs.ErrClosed}, []error{ErrKeyFileInUse})
		case <-time.After(5 * time.Second):
			t.Error("the Create waits for the lease after Close began")
			_ = holder.Close()
			<-created
		}
		if err := <-closed; err != nil {
			t.Errorf("Close = %v, want nil", err)
		}
		checkNoWrite(t, f, path)
		_ = holder.Close()
		checkNoLease(t, path)
	})
	t.Run("Create after the lease", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		closed := make(chan error, 1)
		stubAcquireLease(t, func(ctx context.Context, lockPath string) (*filesafe.Lease, error) {
			l, err := filesafe.AcquireLease(ctx, lockPath)
			go func() { closed <- f.Close() }()
			<-f.st.closing
			return l, err
		})
		checkErr(t, f.Create(t.Context()), path, []error{fs.ErrClosed}, nil)
		if err := <-closed; err != nil {
			t.Errorf("Close = %v, want nil", err)
		}
		checkNoWrite(t, f, path)
		checkNoLease(t, path)
	})
	t.Run("Rotate after the lease check", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		entered, release := make(chan struct{}), make(chan struct{})
		stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
			close(entered)
			<-release
			return l.Covers()
		})
		before := statePath(t, path)
		rotated := make(chan error, 1)
		go func() { rotated <- f.Rotate(t.Context()) }()
		<-entered
		closed := make(chan error, 1)
		go func() { closed <- f.Close() }()
		<-f.st.closing
		close(release)
		checkErr(t, <-rotated, path, []error{fs.ErrClosed}, nil)
		if err := <-closed; err != nil {
			t.Errorf("Close = %v, want nil", err)
		}
		checkUnchanged(t, path, before)
		checkNoLease(t, path)
	})
	// A call whose re-read Close waited for found nothing to write, or what
	// refuses the write; its answer is Close's whatever it found.
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, path string) *KeyFile
		write func(f *KeyFile) func(context.Context) error
		isNot []error
	}{
		{"Rotate with a previous key", func(t *testing.T, path string) *KeyFile {
			f := createKeyFile(t, path)
			if err := f.Rotate(t.Context()); err != nil {
				t.Fatalf("Rotate: %v", err)
			}
			return f
		}, func(f *KeyFile) func(context.Context) error { return f.Rotate }, []error{ErrRotationPending}},
		{"Retire with no previous key", createKeyFile, func(f *KeyFile) func(context.Context) error { return f.Retire }, nil},
		{"Rotate over a changed file", func(t *testing.T, path string) *KeyFile {
			f := createKeyFile(t, path)
			writeKeyFile(t, filepath.Dir(path), keyFileText(t, "two keys"), 0o600)
			return f
		}, func(f *KeyFile) func(context.Context) error { return f.Rotate }, []error{ErrKeyFileChanged}},
		{"Create over another file", func(t *testing.T, path string) *KeyFile {
			f := openKeyless(t, path)
			writeKeyFile(t, filepath.Dir(path), keyFileText(t, "one key"), 0o600)
			return f
		}, func(f *KeyFile) func(context.Context) error { return f.Create }, []error{ErrKeyExists}},
	} {
		t.Run(tc.name+" during the re-read", func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := tc.setup(t, path)
			before := statePath(t, path)
			entered, release := make(chan struct{}), make(chan struct{})
			stubOpenRegularNoFollow(t, func(root *os.Root, name string) (*os.File, os.FileInfo, error) {
				close(entered)
				<-release
				return filesafe.OpenRegularInRootNoFollow(root, name)
			})
			written := make(chan error, 1)
			go func() { written <- tc.write(f)(t.Context()) }()
			<-entered
			closed := make(chan error, 1)
			go func() { closed <- f.Close() }()
			<-f.st.closing
			close(release)
			checkErr(t, <-written, path, []error{fs.ErrClosed}, tc.isNot)
			if err := <-closed; err != nil {
				t.Errorf("Close = %v, want nil", err)
			}
			checkUnchanged(t, path, before)
			checkNoLease(t, path)
		})
	}
}

// parentNotSynced is EnsurePrivateDir's answer when dir's parent could not
// be fsynced, dir left in place.
func parentNotSynced(dir string) error {
	return fmt.Errorf("%w: %s: %w", filesafe.ErrParentNotSynced, dir, syscall.EIO)
}

// parentUnreadable is EnsurePrivateDir's answer when dir's parent can be
// traversed but not read, so no sync can open it.
func parentUnreadable(dir string) error {
	parent := filepath.Dir(dir)
	return fmt.Errorf("filesafe: parent %s is not readable by the effective uid (%s left in place): %w",
		parent, dir, &fs.PathError{Op: "open", Path: parent, Err: syscall.EACCES})
}

// TestCreateDirNotDurable checks Create through the ensurePrivateDir seam
// against filesafe's ErrParentNotSynced (an entry never synced into its
// parent "can vanish in a crash", filesafe's docs/durability.md; the
// directory is left for a retry): a failed parent sync is ErrNotDurable, an
// unreadable parent fs.ErrPermission, and neither writes a key. A KeyFile
// over its own write runs no directory step.
func TestCreateDirNotDurable(t *testing.T) {
	keyDir := func(t *testing.T) (dir, path string) {
		dir = filepath.Join(privateDir(t), "keys")
		return dir, filepath.Join(dir, "sealing.key")
	}
	for _, tc := range []struct {
		name   string
		found  bool
		answer func(dir string) error
		is     []error
		isNot  []error
	}{
		{
			"parent sync failed, directory made", false, parentNotSynced,
			[]error{ErrNotDurable, filesafe.ErrParentNotSynced},
			[]error{ErrKeyExists},
		},
		{
			"parent sync failed, directory found", true, parentNotSynced,
			[]error{ErrNotDurable, filesafe.ErrParentNotSynced},
			[]error{ErrKeyExists},
		},
		{
			"parent unreadable", false, parentUnreadable,
			[]error{fs.ErrPermission},
			[]error{ErrNotDurable, ErrUnsafeKeyFile, ErrKeyExists},
		},
	} {
		t.Run("from keyless, "+tc.name, func(t *testing.T) {
			dir, path := keyDir(t)
			if tc.found {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			f := openKeyless(t, path)
			failing := true
			stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
				if !failing {
					return filesafe.EnsurePrivateDir(d, opts...)
				}
				// filesafe leaves the directory, made or found, on both answers.
				if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
					t.Errorf("mkdir: %v", err)
				}
				return filesafe.PrivateDirResult{}, tc.answer(d)
			})
			checkErr(t, f.Create(t.Context()), dir, tc.is, tc.isNot)
			checkNoWrite(t, f, path)
			if _, err := os.Lstat(path + lockSuffix); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(the lock file) = %v; want no lease taken", err)
			}
			failing = false
			if err := f.Create(t.Context()); err != nil {
				t.Fatalf("Create once the directory is healthy: %v", err)
			}
		})
	}
	// written returns a KeyFile holding the uninstalled write of a Create
	// filesafe did not report durable.
	written := func(t *testing.T, path string) *KeyFile {
		t.Helper()
		f := openKeyless(t, path)
		on := notDurable(t)
		if err := f.Create(t.Context()); !errors.Is(err, ErrNotDurable) {
			t.Fatalf("Create = %v, want ErrNotDurable", err)
		}
		*on = false
		return f
	}
	// A retry over the KeyFile's own write works in the directory it opened,
	// so it runs no directory step, whose answer cannot change its own.
	t.Run("from keyless, written, retried with the directory step failing", func(t *testing.T) {
		_, path := keyDir(t)
		f := written(t, path)
		w := statePath(t, path)
		stubEnsurePrivateDir(t, func(d string, _ ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			t.Errorf("the retry called EnsurePrivateDir(%s)", d)
			return filesafe.PrivateDirResult{}, parentNotSynced(d)
		})
		if err := f.Create(t.Context()); err != nil {
			t.Fatalf("Create over its own write = %v, want nil", err)
		}
		if got := statePath(t, path).data; got != w.data {
			t.Errorf("the path holds %q, want the written file's bytes %q", got, w.data)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
	// A removed key directory takes the write with it, and the opened
	// directory is no longer the path's: the retry answers ErrKeyFileChanged,
	// makes no directory, and keeps the lease, so the KeyFile is closed and
	// the path opened again.
	t.Run("from keyless, written, directory removed", func(t *testing.T) {
		dir, path := keyDir(t)
		f := written(t, path)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		checkErr(t, f.Create(t.Context()), path, []error{ErrKeyFileChanged}, []error{ErrKeyExists, ErrNotDurable})
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the key directory) = %v; want none made", err)
		}
		if f.st.src.lease == nil {
			t.Error("the KeyFile gave up the lease")
		}
		checkNoKey(t, f.Sealer())
	})
	// A lock file in a directory made again guards that directory, not the
	// one the KeyFile opened (flock(2) locks an open file).
	t.Run("from keyless, written, directory made again with a lock file", func(t *testing.T) {
		dir, path := keyDir(t)
		f := written(t, path)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+lockSuffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		lock := statePath(t, path+lockSuffix)
		retrying := true
		stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			if retrying {
				t.Errorf("the retry called EnsurePrivateDir(%s)", d)
			}
			return filesafe.EnsurePrivateDir(d, opts...)
		})
		checkErr(t, f.Create(t.Context()), dir, []error{ErrKeyFileChanged}, []error{ErrKeyExists, ErrNotDurable})
		if f.st.src.lease == nil || !f.st.pending.set() {
			t.Errorf("the KeyFile holds a lease %v and its write %v; want both kept", f.st.src.lease != nil, f.st.pending.set())
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(the key path) = %v; want no key made in the new directory", err)
		}
		checkUnchanged(t, path+lockSuffix, lock)
		checkNoLease(t, path)
		checkNoKey(t, f.Sealer())
		retrying = false
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		createKeyFile(t, path)
	})
	t.Run("from keyless, written, lease check fails", func(t *testing.T) {
		_, path := keyDir(t)
		f := written(t, path)
		failing := true
		stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
			if failing {
				return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EIO}
			}
			return l.Covers()
		})
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), path+lockSuffix, []error{syscall.EIO}, []error{ErrKeyExists})
		checkUnchanged(t, path, before)
		checkInUse(t, path)
		failing = false
		if err := f.Create(t.Context()); err != nil {
			t.Errorf("Create with the lookup healthy = %v, want nil over its own write", err)
		}
	})
	// A failed lease check cannot tell whether the path still leads to the
	// KeyFile's write, so the directory step, which can make a directory at
	// the path, does not run, and the lookup's error answers.
	t.Run("from keyless, written, lease check and directory fail", func(t *testing.T) {
		_, path := keyDir(t)
		f := written(t, path)
		failing := true
		stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
			if failing {
				return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EIO}
			}
			return l.Covers()
		})
		stubEnsurePrivateDir(t, func(d string, opts ...filesafe.PrivateDirOption) (filesafe.PrivateDirResult, error) {
			if failing {
				return filesafe.PrivateDirResult{}, parentNotSynced(d)
			}
			return filesafe.EnsurePrivateDir(d, opts...)
		})
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), path+lockSuffix, []error{syscall.EIO}, []error{ErrKeyExists, ErrNotDurable})
		checkUnchanged(t, path, before)
		checkInUse(t, path)
		failing = false
		if err := f.Create(t.Context()); err != nil {
			t.Errorf("Create with the lookup and directory healthy = %v, want nil over its own write", err)
		}
	})
	// The lock file lookup refused (lstat(2) EACCES) in a key directory
	// another user owns at 0700 is that directory's refusal, as for Rotate
	// and Retire (TestNotDurable) and as TestForeignKeyDirTaken shows for a
	// real one.
	t.Run("from keyless, written, lease check refused in another user's directory", func(t *testing.T) {
		dir, path := keyDir(t)
		f := written(t, path)
		foreign := true
		stubLeaseCovers(t, func(l *filesafe.Lease) (bool, error) {
			if foreign {
				return false, &fs.PathError{Op: "lstat", Path: path + lockSuffix, Err: syscall.EACCES}
			}
			return l.Covers()
		})
		stubCheckPrivateDir(t, func(d string) error {
			if foreign && d == dir {
				return fmt.Errorf("%w: %w", &filesafe.NotOwnedError{Name: d, Owner: -1, EUID: int64(os.Geteuid())},
					&fs.PathError{Op: "open", Path: d, Err: syscall.EACCES})
			}
			return filesafe.CheckPrivateDir(d)
		})
		before := statePath(t, path)
		checkErr(t, f.Create(t.Context()), dir, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned, fs.ErrPermission}, []error{ErrKeyExists, ErrKeyFileChanged})
		checkUnchanged(t, path, before)
		checkLeaseHeld(t, path)
		foreign = false
		if err := f.Create(t.Context()); err != nil {
			t.Errorf("Create with the directory this user's again = %v, want nil over its own write", err)
		}
		checkSeals(t, f.Sealer(), lineIDs(readKeyLines(t, path)))
	})
}

// leaseChildMode names what the helper process of TestLeaseAcrossProcesses
// does with the key file in its working directory.
const leaseChildMode = "SEALED_TEST_LEASE_MODE"

// TestLeaseAcrossProcesses checks the lease against another process, this
// test binary started again (flock(2): a lock belongs to an open file
// description, and an exclusive one excludes every other): while this
// process holds the key file, the child's OpenKeyFile answers
// ErrKeyFileInUse at its deadline; after Close a child opens the file,
// rotates and exits, and this process opens the rotated file.
func TestLeaseAcrossProcesses(t *testing.T) {
	if mode := os.Getenv(leaseChildMode); mode != "" {
		leaseChild(t, mode)
		return
	}
	path := filepath.Join(privateDir(t), "sealing.key")
	a := createKeyFile(t, path)
	ids := a.Sealer().KeyIDs()
	if out, err := runLeaseChild(t, path, "held"); err != nil {
		t.Fatalf("the child holding off: %v\n%s", err, out)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out, err := runLeaseChild(t, path, "rotate")
	if err != nil {
		t.Fatalf("the child rotating: %v\n%s", err, out)
	}
	got := openKeyFile(t, path).Sealer().KeyIDs()
	if got.Previous != ids.Current || got.Current == ids.Current || !strings.Contains(out, "rotated "+got.Current) {
		t.Errorf("KeyIDs after the child's Rotate = %+v; want the child's new key over %s\n%s", got, ids.Current, out)
	}
}

func runLeaseChild(t *testing.T, path, mode string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLeaseAcrossProcesses$", "-test.count=1")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = append(os.Environ(), leaseChildMode+"="+mode)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// leaseChild is the helper process's side, on sealing.key in its working
// directory: "held" expects ErrKeyFileInUse at a 200 ms deadline, and
// "rotate" opens, rotates and prints the new id.
func leaseChild(t *testing.T, mode string) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	path := filepath.Join(wd, "sealing.key")
	switch mode {
	case "held":
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		f, err := OpenKeyFile(ctx, path)
		if f != nil {
			_ = f.Close()
		}
		if !errors.Is(err, ErrKeyFileInUse) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("OpenKeyFile in a second process = %v, want ErrKeyFileInUse at its deadline", err)
		}
	case "rotate":
		f := openKeyFile(t, path)
		if err := f.Rotate(t.Context()); err != nil {
			t.Fatalf("Rotate in a second process: %v", err)
		}
		fmt.Println("rotated", f.Sealer().KeyIDs().Current)
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
}
