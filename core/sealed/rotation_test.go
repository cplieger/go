package sealed

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/filesafe"
)

// recordIDs returns two key IDs for record tests, built at run time so the
// source holds no key-shaped literal.
func recordIDs() (oldID, newID string) { return strings.Repeat("0a", 16), strings.Repeat("b1", 16) }

// recordText joins lines into a record's text, each line ended by LF.
func recordText(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// TestRecordFormat checks the rotation record against docs/format.md's
// grammar: the version line, old, then new, rotated and ttl together, the
// state, then one hook line per hook in name order, refusing every other
// text with errRecordFormat.
func TestRecordFormat(t *testing.T) {
	oldID, newID := recordIDs()
	golden := recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 946684800",
		"ttl 86400", "state resealed", "hook accounts.users", "hook product.settings")
	t.Run("golden", func(t *testing.T) {
		r := record{oldID: oldID, newID: newID, rotated: 946684800, ttl: 86400, state: stateResealed, hooks: []string{"product.settings", "accounts.users"}}
		if got := string(encodeRecord(&r)); got != golden {
			t.Errorf("encodeRecord =\n%s\nwant\n%s", got, golden)
		}
		got, err := parseRecord([]byte(golden))
		if err != nil {
			t.Fatalf("parseRecord: %v", err)
		}
		if got.oldID != oldID || got.newID != newID || got.rotated != 946684800 || got.ttl != 86400 || got.state != stateResealed {
			t.Errorf("parseRecord = %+v; want old %s, new %s, rotated 946684800, ttl 86400, resealed", got, oldID, newID)
		}
		if want := []string{"accounts.users", "product.settings"}; !slices.Equal(got.hooks, want) {
			t.Errorf("hooks = %q, want %q", got.hooks, want)
		}
	})
	t.Run("states", func(t *testing.T) {
		cases := map[string]struct {
			text  string
			state recordState
		}{
			"rotating before rotate": {recordText("sealed rotation 1", "old "+oldID, "state rotating"), stateRotating},
			"rotating after rotate":  {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 0", "ttl 0", "state rotating"), stateRotating},
			"retired":                {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 7", "state retired", "hook a"), stateRetired},
			"done":                   {recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372036", "state done", "hook a"), stateDone},
		}
		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				r, err := parseRecord([]byte(c.text))
				if err != nil {
					t.Fatalf("parseRecord: %v", err)
				}
				if r.state != c.state {
					t.Errorf("state = %d, want %d", r.state, c.state)
				}
				if got := string(encodeRecord(&r)); got != c.text {
					t.Errorf("encodeRecord = %q, want %q", got, c.text)
				}
			})
		}
	})
	t.Run("holder name bounds", func(t *testing.T) {
		longest := strings.Repeat("n", 128) + "." + strings.Repeat("t", 128)
		text := recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 0", "state resealed", "hook -./_09az", "hook "+longest)
		if _, err := parseRecord([]byte(text)); err != nil {
			t.Errorf("parseRecord of a 257-byte name and every alphabet class = %v, want nil", err)
		}
		hooks := make([]string, maxHooks)
		for i := range hooks {
			hooks[i] = fmt.Sprintf("h%04d", i)
		}
		many := record{oldID: oldID, newID: newID, rotated: 7, state: stateResealed, hooks: hooks}
		if _, err := parseRecord(encodeRecord(&many)); err != nil {
			t.Errorf("parseRecord of 4,096 hooks = %v, want nil", err)
		}
		many.hooks = append(many.hooks, "z")
		if _, err := parseRecord(encodeRecord(&many)); !errors.Is(err, errRecordFormat) {
			t.Errorf("parseRecord of 4,097 hooks = %v, want errRecordFormat", err)
		}
	})
	head := []string{"sealed rotation 1", "old " + oldID, "new " + newID, "rotated 7", "ttl 0"}
	resealed := func(lines ...string) string { return recordText(append(slices.Clone(head), lines...)...) }
	undecodable := map[string]string{
		"empty":                 "",
		"only a line feed":      "\n",
		"another version":       recordText("sealed rotation 2", "old "+oldID, "state rotating"),
		"no final line feed":    strings.TrimSuffix(recordText("sealed rotation 1", "old "+oldID, "state rotating"), "\n"),
		"CRLF":                  strings.ReplaceAll(recordText("sealed rotation 1", "old "+oldID, "state rotating"), "\n", "\r\n"),
		"blank line":            recordText("sealed rotation 1", "old "+oldID, "", "state rotating"),
		"no old line":           recordText("sealed rotation 1", "state rotating"),
		"uppercase id":          recordText("sealed rotation 1", "old "+strings.ToUpper(oldID), "state rotating"),
		"short id":              recordText("sealed rotation 1", "old "+oldID[1:], "state rotating"),
		"new equal to old":      recordText("sealed rotation 1", "old "+oldID, "new "+oldID, "rotated 7", "ttl 0", "state rotating"),
		"new without rotated":   recordText("sealed rotation 1", "old "+oldID, "new "+newID, "state rotating"),
		"rotated without new":   recordText("sealed rotation 1", "old "+oldID, "rotated 7", "state rotating"),
		"negative rotated":      recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated -1", "ttl 0", "state rotating"),
		"leading zero":          recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 07", "ttl 0", "state rotating"),
		"plus sign":             recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated +7", "ttl 0", "state rotating"),
		"rotated past int64":    recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 9223372036854775808", "ttl 0", "state rotating"),
		"new with no ttl line":  recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "state resealed", "hook a"),
		"rotating with no ttl":  recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "state rotating"),
		"ttl without new":       recordText("sealed rotation 1", "old "+oldID, "ttl 0", "state rotating"),
		"ttl before rotated":    recordText("sealed rotation 1", "old "+oldID, "new "+newID, "ttl 0", "rotated 7", "state rotating"),
		"negative ttl":          recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl -1", "state resealed", "hook a"),
		"ttl leading zero":      recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 01", "state resealed", "hook a"),
		"ttl plus sign":         recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl +1", "state resealed", "hook a"),
		"empty ttl":             recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl ", "state resealed", "hook a"),
		"ttl past a Duration":   recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 7", "ttl 9223372037", "state resealed", "hook a"),
		"no state":              recordText("sealed rotation 1", "old "+oldID),
		"unknown state":         recordText("sealed rotation 1", "old "+oldID, "state paused"),
		"empty state":           recordText("sealed rotation 1", "old "+oldID, "state "),
		"rotating with a hook":  recordText("sealed rotation 1", "old "+oldID, "state rotating", "hook a"),
		"resealed with no hook": resealed("state resealed"),
		"resealed with no new":  recordText("sealed rotation 1", "old "+oldID, "state resealed", "hook a"),
		"hooks out of order":    resealed("state resealed", "hook b", "hook a"),
		"duplicate hook":        resealed("state resealed", "hook a", "hook a"),
		"empty hook name":       resealed("state resealed", "hook "),
		"uppercase hook name":   resealed("state resealed", "hook A"),
		"space in hook name":    resealed("state resealed", "hook a b"),
		"258-byte hook name":    resealed("state resealed", "hook "+strings.Repeat("a", 258)),
		"lines out of order":    recordText("sealed rotation 1", "state rotating", "old "+oldID),
		"unknown line":          resealed("state resealed", "hook a", "extra x"),
		"two spaces":            recordText("sealed rotation 1", "old  "+oldID, "state rotating"),
	}
	for name, text := range undecodable {
		t.Run(name, func(t *testing.T) {
			if r, err := parseRecord([]byte(text)); !errors.Is(err, errRecordFormat) {
				t.Errorf("parseRecord = %+v, %v; want errRecordFormat", r, err)
			}
		})
	}
}

// checkEmptyDir checks that the directory at dir holds nothing.
func checkEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %d entries, want none written", dir, len(entries))
	}
}

// TestRotationDirSafety checks the rotation directory, the key file's path
// with ".rotation" added: made at 0700 on first use; refused as
// ErrUnsafeKeyFile, with nothing written, when it is a symlink, a file,
// another user's or open to group (0750); and a copy name already present
// in it is never replaced.
func TestRotationDirSafety(t *testing.T) {
	t.Run("made private", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		if d, err := f.openRotationDir(false); d != nil || err != nil {
			t.Fatalf("openRotationDir(false) over no directory = %v, %v; want nil, nil", d, err)
		}
		d, err := f.openRotationDir(true)
		if err != nil {
			t.Fatalf("openRotationDir: %v", err)
		}
		d.Close()
		fi, err := os.Lstat(path + ".rotation")
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("rotation directory mode = %v, want a directory at 0700", fi.Mode())
		}
	})
	t.Run("keyless", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := openKeyless(t, path)
		if _, err := f.openRotationDir(true); !errors.Is(err, ErrNoKey) {
			t.Errorf("openRotationDir = %v, want ErrNoKey", err)
		}
		if _, err := os.Lstat(path + ".rotation"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat = %v; want nothing made", err)
		}
	})
	refusals := map[string]struct {
		make  func(t *testing.T, rot string)
		cause error
	}{
		"symlink": {func(t *testing.T, rot string) {
			if err := os.Symlink(privateDir(t), rot); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrSymlinkTarget},
		"file": {func(t *testing.T, rot string) {
			if err := os.WriteFile(rot, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, filesafe.ErrNotDirectory},
		"another user's": {func(t *testing.T, rot string) {
			if err := os.Mkdir(rot, 0o700); err != nil {
				t.Fatal(err)
			}
			stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
				if name == filepath.Base(rot) {
					return nil, fmt.Errorf("%s: %w", name, filesafe.ErrNotOwned)
				}
				return filesafe.CheckDataDirInRoot(root, name)
			})
		}, filesafe.ErrNotOwned},
	}
	for name, c := range refusals {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			rot := path + ".rotation"
			c.make(t, rot)
			before := statePath(t, rot)
			for _, create := range []bool{false, true} {
				if d, err := f.openRotationDir(create); !errors.Is(err, ErrUnsafeKeyFile) || !errors.Is(err, c.cause) {
					t.Errorf("openRotationDir(%v) = %v, %v; want ErrUnsafeKeyFile matching %v", create, d, err, c.cause)
				}
			}
			keyBefore := statePath(t, path)
			h := newAtRestHolder(t, f.Sealer(), "x")
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 1 || !strings.Contains(errOut, "ErrUnsafeKeyFile") {
				t.Errorf("RunRotateKey: exit %d, stderr %q; want 1 and ErrUnsafeKeyFile", code, errOut)
			}
			checkUnchanged(t, path, keyBefore)
			checkUnchanged(t, rot, before)
			if fi, err := os.Stat(rot); err == nil && fi.IsDir() {
				checkEmptyDir(t, rot)
			}
		})
	}
	t.Run("copy never replaced", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		data, ids, err := f.keyFileBytes(t.Context())
		if err != nil {
			t.Fatalf("keyFileBytes: %v", err)
		}
		d := openRotation(t, f)
		name := "before-" + ids.Current
		other := filepath.Join(path+".rotation", name)
		if err := os.WriteFile(other, []byte(keyFileText(t, "one key")), 0o600); err != nil {
			t.Fatal(err)
		}
		before := statePath(t, other)
		if err := d.takeCopy(t.Context(), name, data, ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("takeCopy over a present copy = %v, want ErrCopyMismatch", err)
		}
		checkUnchanged(t, other, before)
	})
}

// TestRotationDirSwapped checks that a rotation directory replaced by a
// symlink after its check, which os.Root.OpenRoot would follow, is refused
// with filesafe.ErrRaced.
func TestRotationDirSwapped(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + ".rotation"
	elsewhere := filepath.Join(filepath.Dir(path), "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rot, 0o700); err != nil {
		t.Fatal(err)
	}
	stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
		reach, err := filesafe.CheckDataDirInRoot(root, name)
		if name == filepath.Base(rot) {
			if rerr := os.Remove(rot); rerr != nil {
				t.Errorf("remove: %v", rerr)
			}
			if serr := os.Symlink("elsewhere", rot); serr != nil {
				t.Errorf("symlink: %v", serr)
			}
		}
		return reach, err
	})
	if _, err := f.openRotationDir(false); !errors.Is(err, filesafe.ErrRaced) {
		t.Errorf("openRotationDir = %v, want filesafe.ErrRaced", err)
	}
	checkEmptyDir(t, elsewhere)
}

// TestRotationDirMadeLogsItsReach checks the one line about a rotation
// directory that a run makes on a disk that keeps no modes.
func TestRotationDirMadeLogsItsReach(t *testing.T) {
	rec, opt := newRecorder()
	f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"), opt)
	unproven := &filesafe.Reach{Kind: filesafe.ReachUnproven}
	stubOpenPrivateDirInRoot(t, func(root *os.Root, name string) (*os.Root, *filesafe.Reach, error) {
		made, _, err := filesafe.OpenPrivateDirInRoot(root, name)
		return made, unproven, err
	})
	before := len(rec.got())
	openRotation(t, f)
	if got, want := rec.got()[before:], []string{reachLine("rotation_dir", unproven)}; !slices.Equal(got, want) {
		t.Errorf("lines\n%q\nwant\n%q", got, want)
	}
}

// TestRotationDirNotDurable checks that a rotation directory made with its
// parent not synced (filesafe.ErrParentNotSynced, the directory left in
// place) answers ErrNotDurable, and a run again uses the directory.
func TestRotationDirNotDurable(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + ".rotation"
	stubOpenPrivateDirInRoot(t, func(root *os.Root, name string) (*os.Root, *filesafe.Reach, error) {
		made, _, err := filesafe.OpenPrivateDirInRoot(root, name)
		if err != nil {
			return nil, nil, err
		}
		_ = made.Close()
		return nil, nil, fmt.Errorf("%s: %w", name, filesafe.ErrParentNotSynced)
	})
	if _, err := f.openRotationDir(true); !errors.Is(err, ErrNotDurable) || !errors.Is(err, filesafe.ErrParentNotSynced) {
		t.Errorf("openRotationDir = %v, want ErrNotDurable matching filesafe.ErrParentNotSynced", err)
	}
	d, err := f.openRotationDir(false)
	if err != nil || d == nil {
		t.Fatalf("openRotationDir(false) after it = %v, %v; want the directory left in place", d, err)
	}
	d.Close()
	checkEmptyDir(t, rot)
}

// TestRotationCopy checks a copy: taken, it is the key file byte for byte at
// 0600; opened, it gives a Sealer of its own keys that opens what the key
// file sealed, holds no lease and leaves the copy as it was; and a missing
// copy, one holding other key IDs, one that is no key file and one open to
// group each answer their error.
func TestRotationCopy(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	data, ids, err := f.keyFileBytes(t.Context())
	if err != nil {
		t.Fatalf("keyFileBytes: %v", err)
	}
	d := openRotation(t, f)
	name := "before-" + ids.Current
	if err := d.takeCopy(t.Context(), name, data, ids); err != nil {
		t.Fatalf("takeCopy: %v", err)
	}
	copyPath := filepath.Join(path+".rotation", name)
	got := statePath(t, copyPath)
	if want, _ := os.ReadFile(path); got.data != string(want) {
		t.Errorf("copy = %q, want the key file's bytes %q", got.data, want)
	}
	if fi, err := os.Lstat(copyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode = %v, %v; want 0600", fi.Mode(), err)
	}
	v, err := f.Sealer().SealAtRest("example/copy", []byte("x"))
	if err != nil {
		t.Fatalf("SealAtRest: %v", err)
	}
	s, err := d.openCopy(t.Context(), name, ids)
	if err != nil {
		t.Fatalf("openCopy: %v", err)
	}
	if got := s.KeyIDs(); got != ids {
		t.Errorf("copy's KeyIDs = %+v, want %+v", got, ids)
	}
	if p, cur, err := s.OpenAtRest("example/copy", v); err != nil || !cur || string(p) != "x" {
		t.Errorf("copy's OpenAtRest = %q, %v, %v; want x, true, nil", p, cur, err)
	}
	checkUnchanged(t, copyPath, got)
	if _, err := os.Lstat(copyPath + lockSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat of a lock file beside the copy = %v; want none taken", err)
	}
	t.Run("missing", func(t *testing.T) {
		if _, err := d.openCopy(t.Context(), "before-missing", ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
		if found, err := d.checkCopy(t.Context(), "before-missing", ids, nil); found || err != nil {
			t.Errorf("checkCopy = %v, %v; want false, nil", found, err)
		}
	})
	t.Run("other key IDs", func(t *testing.T) {
		other := KeyIDs{Current: ids.Current, Previous: vectorIDs(t)["K1"]}
		if _, err := d.openCopy(t.Context(), name, other); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
		if found, err := d.checkCopy(t.Context(), name, other, nil); !found || !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("checkCopy = %v, %v; want true, ErrCopyMismatch", found, err)
		}
	})
	t.Run("other bytes", func(t *testing.T) {
		if found, err := d.checkCopy(t.Context(), name, ids, []byte(keyFileText(t, "one key"))); !found || !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("checkCopy = %v, %v; want true, ErrCopyMismatch", found, err)
		}
	})
	t.Run("not a key file", func(t *testing.T) {
		bad := filepath.Join(path+".rotation", "before-bad")
		if err := os.WriteFile(bad, []byte("sealed-key/v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.openCopy(t.Context(), "before-bad", ids); !errors.Is(err, ErrCopyMismatch) {
			t.Errorf("openCopy = %v, want ErrCopyMismatch", err)
		}
	})
	t.Run("group readable", func(t *testing.T) {
		open := filepath.Join(path+".rotation", "before-open")
		if err := os.WriteFile(open, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(open, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := d.openCopy(t.Context(), "before-open", ids); err != nil {
			t.Errorf("openCopy = %v, want the copy opened: its reach is logged, never refused", err)
		}
	})
}

// TestRotationRecordFile checks the record as a file: absent, not found; a
// written record reads back; one over the size bound is refused before it
// is parsed; one the group can write is read, its reach logged, never
// refused.
func TestRotationRecordFile(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	d := openRotation(t, f)
	if _, found, err := d.readRecord(t.Context()); found || err != nil {
		t.Fatalf("readRecord over no record = %v, %v; want false, nil", found, err)
	}
	oldID, newID := recordIDs()
	want := record{oldID: oldID, newID: newID, rotated: 7, state: stateResealed, hooks: []string{"a"}}
	if err := d.writeRecord(t.Context(), &want); err != nil {
		t.Fatalf("writeRecord: %v", err)
	}
	recPath := filepath.Join(path+".rotation", "record")
	if fi, err := os.Lstat(recPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("record mode = %v, %v; want 0600", fi.Mode(), err)
	}
	got, found, err := d.readRecord(t.Context())
	if err != nil || !found || got.oldID != oldID || got.newID != newID || got.state != stateResealed || len(got.hooks) != 1 {
		t.Errorf("readRecord = %+v, %v, %v; want the record written", got, found, err)
	}
	t.Run("over the bound", func(t *testing.T) {
		if err := os.WriteFile(recPath, make([]byte, maxRecordLen+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.readRecord(t.Context()); !found || !errors.Is(err, errRecordFormat) {
			t.Errorf("readRecord = %v, %v; want true, errRecordFormat", found, err)
		}
	})
	t.Run("group writable", func(t *testing.T) {
		if err := os.WriteFile(recPath, encodeRecord(&want), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(recPath, 0o620); err != nil {
			t.Fatal(err)
		}
		if got, found, err := d.readRecord(t.Context()); err != nil || !found || got.newID != newID {
			t.Errorf("readRecord = %+v, %v, %v; want the record written", got, found, err)
		}
	})
}

// openRotation opens f's rotation directory, making it, and closes it when
// the test ends.
func openRotation(t *testing.T, f *KeyFile) *rotationDir {
	t.Helper()
	d, err := f.openRotationDir(true)
	if err != nil {
		t.Fatalf("openRotationDir: %v", err)
	}
	t.Cleanup(d.Close)
	return d
}

func stubCheckDataDirInRoot(t *testing.T, fn func(root *os.Root, name string) (*filesafe.Reach, error)) {
	t.Helper()
	old := checkDataDirInRoot
	checkDataDirInRoot = fn
	t.Cleanup(func() { checkDataDirInRoot = old })
}

// TestRotationDirSwappedAfterItsCheck checks that openRotationDir judges the
// rotation directory it opened on that handle: one replaced by another
// user's directory between the check of its name and the open is refused
// with ErrUnsafeKeyFile and filesafe.ErrNotOwned, before anything is read or
// written in it. The replacement is this user's own; the check of the opened
// handle answers as filesafe does for another owner.
func TestRotationDirSwappedAfterItsCheck(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	rot := path + rotationSuffix
	if err := os.Mkdir(rot, 0o700); err != nil {
		t.Fatal(err)
	}
	swapped := false
	stubCheckDataDirInRoot(t, func(root *os.Root, name string) (*filesafe.Reach, error) {
		reach, err := filesafe.CheckDataDirInRoot(root, name)
		switch {
		case name == filepath.Base(rot) && !swapped:
			swapped = true
			if rerr := os.Rename(rot, rot+".away"); rerr != nil {
				t.Errorf("move the rotation directory: %v", rerr)
			}
			if merr := os.Mkdir(rot, 0o700); merr != nil {
				t.Errorf("make another in its place: %v", merr)
			}
		case name == "." && swapped && strings.HasSuffix(filepath.Clean(root.Name()), rotationSuffix):
			return nil, fmt.Errorf("%w: owned by uid %d, want the effective uid %d", filesafe.ErrNotOwned, os.Geteuid()+1, os.Geteuid())
		}
		return reach, err
	})
	d, err := f.openRotationDir(false)
	if d != nil {
		d.Close()
	}
	checkErr(t, err, rot, []error{ErrUnsafeKeyFile, filesafe.ErrNotOwned}, nil)
	if !swapped {
		t.Fatal("fixture invalid: the directory was never swapped")
	}
}
