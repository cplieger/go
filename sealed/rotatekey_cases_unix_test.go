//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
)

// treeState records the key directory of the key file at path and every
// path under it, the rotation directory and its files included.
func treeState(t *testing.T, path string) map[string]pathState {
	t.Helper()
	got := map[string]pathState{}
	err := filepath.WalkDir(filepath.Dir(path), func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			got[p] = statePath(t, p)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk the key directory: %v", err)
	}
	return got
}

// checkTreeUnchanged checks that no byte under the key directory of path
// changed since before: no path added or removed, and each one the same
// file, unmodified, holding the same bytes.
func checkTreeUnchanged(t *testing.T, path string, before map[string]pathState) {
	t.Helper()
	after := treeState(t, path)
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s was written", filepath.Base(p))
		}
	}
	for p, was := range before {
		fi, err := os.Lstat(p)
		switch {
		case err != nil:
			t.Errorf("%s: %v; want it kept", filepath.Base(p), err)
		case !was.id.Matches(fi) || after[p].data != was.data:
			t.Errorf("%s changed", filepath.Base(p))
		}
	}
}

// placeCopy writes text as name in the rotation directory of the key file
// at path, making the directory at 0700, as an operator's restore would.
func placeCopy(t *testing.T, path, name, text string) {
	t.Helper()
	dir := path + rotationSuffix
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// otherKeyFile returns the text of another key file, holding a key of its
// own alone.
func otherKeyFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(privateDir(t), "other.key")
	createKeyFile(t, path)
	return readFile(t, path)
}

// rotatedFile is a key file whose rotation rotate-key completed with the
// one hook "a" over h, closed and opened again as the next run's process
// would open it.
func rotatedFile(t *testing.T, path string) (*KeyFile, *atRestHolder) {
	t.Helper()
	f := createKeyFile(t, path)
	h := newAtRestHolder(t, f.Sealer(), "settings/a")
	if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
		t.Fatalf("rotation: exit %d, stderr %q; want 0", code, errOut)
	}
	return reopen(t, f, path), h
}

// rotatedTimes is the record's rotated line's value.
var rotatedTimes = regexp.MustCompile(`(?m)^rotated (\d+)$`)

// checkComplete checks the state TestRotateKeyFresh pins, for a rotation
// of the key file at path from old key c whose bytes were keyBefore: the
// key file holds a new current key and c; before-C holds keyBefore and
// after-N the key file; the record reads resealed with the hooks in name
// order and a rotation time within lo to hi; and every holder's last
// count is zero and every value is current under f's Sealer.
func checkComplete(t *testing.T, f *KeyFile, path, c, keyBefore string, lo, hi int64, holders map[string]*atRestHolder) {
	t.Helper()
	ids := fileIDs(t, path)
	if ids.Previous != c || ids.Current == "" || ids.Current == c {
		t.Fatalf("key file ids = %+v; want a new current and previous %s", ids, c)
	}
	rot := path + rotationSuffix
	if got := readFile(t, filepath.Join(rot, "before-"+c)); got != keyBefore {
		t.Errorf("before-C = %q, want the key file before %q", got, keyBefore)
	}
	if got, want := readFile(t, filepath.Join(rot, "after-"+ids.Current)), readFile(t, path); got != want {
		t.Errorf("after-N = %q, want the key file %q", got, want)
	}
	rec := readFile(t, filepath.Join(rot, "record"))
	m := rotatedTimes.FindStringSubmatch(rec)
	if m == nil {
		t.Fatalf("record %q has no rotated line", rec)
	}
	rotated, _ := strconv.ParseInt(m[1], 10, 64)
	if rotated < lo || rotated > hi {
		t.Errorf("rotated %d, want within %d to %d", rotated, lo, hi)
	}
	lines := []string{"sealed rotation 1", "old " + c, "new " + ids.Current, "rotated " + m[1], "ttl 0", "state resealed"}
	for _, name := range slices.Sorted(maps.Keys(holders)) {
		lines = append(lines, "hook "+name)
	}
	if want := recordText(lines...); rec != want {
		t.Errorf("record = %q, want %q", rec, want)
	}
	for name, h := range holders {
		if last := h.pendings[len(h.pendings)-1]; last.Stale != 0 || len(last.Unopenable) != 0 {
			t.Errorf("%s: last count = %+v, want zero", name, last)
		}
		h.checkAllCurrent(t, f.Sealer())
	}
}

// stopKind is how stopOnce's write stops.
type stopKind int

const (
	stopRefused    stopKind = iota // fails before the path is touched
	stopNotDurable                 // lands, reported not durable
	stopRenameTook                 // lands, its rename answering EIO
	stopRenameLost                 // its rename answers EIO before it took effect
	stopSignal                     // lands, then the run's context ends
)

// stopOnce makes the first write whose name and data match stop as kind
// says, cancel ending the run's context for stopSignal; every other write
// runs. The flag it returns reports whether the stop fired.
func stopOnce(t *testing.T, kind stopKind, cancel context.CancelFunc, match func(name string, data []byte) bool) *bool {
	t.Helper()
	fired := false
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if fired || !match(name, data) {
			return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
		}
		fired = true
		renameErr := &filesafe.WriteError{Phase: filesafe.PhaseRename, Err: syscall.EIO}
		switch kind {
		case stopRefused:
			return filesafe.Result{}, &filesafe.WriteError{Phase: filesafe.PhaseTempWrite, Err: syscall.EIO}
		case stopRenameLost:
			return filesafe.Result{}, renameErr
		default:
			res, err := filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
			if err != nil {
				return res, err
			}
			return landed(kind, res, renameErr, cancel)
		}
	})
	return &fired
}

// landed applies kind's stop to a write that landed as res.
func landed(kind stopKind, res filesafe.Result, renameErr error, cancel context.CancelFunc) (filesafe.Result, error) {
	switch kind {
	case stopNotDurable:
		res.Durable = false
	case stopRenameTook:
		return filesafe.Result{}, renameErr
	case stopSignal:
		cancel()
	default:
		// stopRefused and stopRenameLost return before the write lands.
	}
	return res, nil
}

// stopsInside is h's hook, its first Reseal sealing one value again and
// then answering an error, as a holder stopped inside its walk.
func stopsInside(h *atRestHolder) ResealHook {
	stopped := false
	hook := h.hook()
	hook.Reseal = func(ctx context.Context, in ResealInput) (int, error) {
		if stopped {
			return h.reseal(ctx, in)
		}
		stopped = true
		for ref, v := range h.values {
			plain, cur, err := in.Sealer.OpenAtRest(holderPurpose, v)
			if err != nil || cur {
				continue
			}
			if h.values[ref], err = in.Sealer.SealAtRest(holderPurpose, plain); err != nil {
				return 0, err
			}
			break
		}
		return 0, errors.New("stopped inside")
	}
	return hook
}

func isRecord(name string, data []byte, has ...string) bool {
	if name != recordName {
		return false
	}
	for _, s := range has {
		if !bytes.Contains(data, []byte(s)) {
			return false
		}
	}
	return true
}

// TestRotateKeyResumes checks that a run stopped at each step, then run
// again in a new process, ends at exit 0 with TestRotateKeyFresh's final
// state, and that a hook whose values its stopped run already re-sealed
// answers 0 on the run again.
func TestRotateKeyResumes(t *testing.T) {
	const keyName = "sealing.key"
	writes := map[string]struct {
		match func(name string, data []byte) bool
		kind  stopKind
	}{
		"after before-C":               {func(n string, d []byte) bool { return isRecord(n, d, "state rotating") }, stopRefused},
		"after the first record write": {func(n string, _ []byte) bool { return n == keyName }, stopRefused},
		"Rotate not durable":           {func(n string, _ []byte) bool { return n == keyName }, stopNotDurable},
		"Rotate renamed, not synced":   {func(n string, _ []byte) bool { return n == keyName }, stopRenameTook},
		"Rotate's rename lost":         {func(n string, _ []byte) bool { return n == keyName }, stopRenameLost},
		"after Rotate, before the record": {func(n string, d []byte) bool {
			return isRecord(n, d, "\nnew ", "state rotating")
		}, stopRefused},
		"after after-N":             {func(n string, _ []byte) bool { return strings.HasPrefix(n, "after-") }, stopSignal},
		"before the resealed write": {func(n string, d []byte) bool { return isRecord(n, d, "state resealed") }, stopRefused},
	}
	for name, w := range writes {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), keyName)
			f := createKeyFile(t, path)
			c, keyBefore := fileIDs(t, path).Current, readFile(t, path)
			a := newAtRestHolder(t, f.Sealer(), "settings/a", "settings/b")
			b := newAtRestHolder(t, f.Sealer(), "user/1")
			hooks := map[string]ResealHook{"a": a.hook(), "b": b.hook()}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fired := stopOnce(t, w.kind, cancel, w.match)
			start := time.Now()
			var out, errOut bytes.Buffer
			if code := RunRotateKey(ctx, RotateInput{KeyFile: f, Hooks: hooks}, nil, &out, &errOut); code != 5 {
				t.Fatalf("stopped run: exit %d, stderr %q; want 5", code, errOut.String())
			}
			if !*fired {
				t.Fatal("the stop never fired")
			}
			resealedFirst := len(a.counts) > 0
			f = reopen(t, f, path)
			if code, _, errOut := runRotate(t, f, hooks); code != 0 {
				t.Fatalf("run again: exit %d, stderr %q; want 0", code, errOut)
			}
			checkComplete(t, f, path, c, keyBefore, ceilSecond(start), ceilSecond(time.Now()), map[string]*atRestHolder{"a": a, "b": b})
			if resealedFirst && (a.counts[len(a.counts)-1] != 0 || b.counts[len(b.counts)-1] != 0) {
				t.Errorf("Reseal answers %v, %v; want 0 on the run again", a.counts, b.counts)
			}
		})
	}
	for _, stopIn := range []string{"a", "b"} {
		t.Run("inside hook "+stopIn, func(t *testing.T) {
			path := filepath.Join(privateDir(t), keyName)
			f := createKeyFile(t, path)
			c, keyBefore := fileIDs(t, path).Current, readFile(t, path)
			start := time.Now()
			holders := map[string]*atRestHolder{
				"a": newAtRestHolder(t, f.Sealer(), "settings/a", "settings/b"),
				"b": newAtRestHolder(t, f.Sealer(), "user/1", "user/2"),
			}
			hooks := map[string]ResealHook{"a": holders["a"].hook(), "b": holders["b"].hook()}
			hooks[stopIn] = stopsInside(holders[stopIn])
			if code, _, errOut := runRotate(t, f, hooks); code != 5 {
				t.Fatalf("stopped run: exit %d, stderr %q; want 5", code, errOut)
			}
			f = reopen(t, f, path)
			if code, _, errOut := runRotate(t, f, hooks); code != 0 {
				t.Fatalf("run again: exit %d, stderr %q; want 0", code, errOut)
			}
			checkComplete(t, f, path, c, keyBefore, ceilSecond(start), ceilSecond(time.Now()), holders)
			if got := holders[stopIn].counts; !slices.Equal(got, []int{1}) {
				t.Errorf("hook %s: Reseal answers after its stop = %v, want [1]", stopIn, got)
			}
			if stopIn == "b" && !slices.Equal(holders["a"].counts, []int{2, 0}) {
				t.Errorf("hook a: Reseal answers = %v, want [2 0]", holders["a"].counts)
			}
		})
	}
}

// TestRotateKeyRecheck checks row 5, a run after a complete rotation: with
// every hook at zero it exits 0 and writes nothing; a value a hook left
// stale is re-sealed, exit 0, the record kept; a completion check still
// failing exits 5; and a run with another set of hooks records the hooks
// it re-sealed (docs/format.md's hook lines).
func TestRotateKeyRecheck(t *testing.T) {
	t.Run("all at zero", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, h := rotatedFile(t, path)
		before := treeState(t, path)
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 || errOut != "" {
			t.Fatalf("exit %d, stderr %q; want 0 and nothing", code, errOut)
		}
		checkTreeUnchanged(t, path, before)
		if !slices.Equal(h.counts, []int{1, 0}) {
			t.Errorf("Reseal answers = %v, want [1 0]", h.counts)
		}
	})
	t.Run("a value left stale", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		missed, err := f.Sealer().SealAtRest(holderPurpose, []byte("settings/missed"))
		if err != nil {
			t.Fatal(err)
		}
		h := newAtRestHolder(t, f.Sealer(), "settings/a")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
			t.Fatalf("rotation: exit %d, stderr %q; want 0", code, errOut)
		}
		f = reopen(t, f, path)
		h.values["settings/missed"] = missed
		recPath := filepath.Join(path+rotationSuffix, recordName)
		rec := readFile(t, recPath)
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		if !slices.Equal(h.counts, []int{1, 1}) {
			t.Errorf("Reseal answers = %v, want [1 1]", h.counts)
		}
		h.checkAllCurrent(t, f.Sealer())
		if got := readFile(t, recPath); got != rec {
			t.Errorf("record = %q, want %q kept", got, rec)
		}
	})
	t.Run("still incomplete", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, _ := rotatedFile(t, path)
		stuck := ResealHook{
			Pending: func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{Stale: 1}, nil },
			Reseal:  func(context.Context, ResealInput) (int, error) { return 0, nil },
		}
		code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": stuck})
		if code != 5 || !strings.HasPrefix(errOut, "rotate-key: ErrResealIncomplete\n") || !strings.Contains(errOut, "hook a") {
			t.Errorf("exit %d, stderr %q; want 5 and ErrResealIncomplete naming hook a", code, errOut)
		}
	})
	t.Run("another set of hooks", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, h := rotatedFile(t, path)
		ids := fileIDs(t, path)
		recPath := filepath.Join(path+rotationSuffix, recordName)
		rotated := rotatedTimes.FindStringSubmatch(readFile(t, recPath))[1]
		b := newAtRestHolder(t, f.Sealer(), "user/1")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"b": b.hook(), "a": h.hook()}); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		want := recordText("sealed rotation 1", "old "+ids.Previous, "new "+ids.Current, "rotated "+rotated, "ttl 0", "state resealed", "hook a", "hook b")
		if got := readFile(t, recPath); got != want {
			t.Errorf("record = %q, want %q", got, want)
		}
	})
}

// TestRotateKeyAdoptsUnrecorded checks row 9, a key file rotated in
// process with no record of it, as a v1 build left it: from before-C
// holding {C}, or from retired-C after an earlier rotation, the run
// records the rotation, re-seals and exits 0, its rotation time no earlier
// than the run's start; with no copy holding C alone it refuses exit 1
// ErrRotationUnknown and writes nothing.
func TestRotateKeyAdoptsUnrecorded(t *testing.T) {
	inProcess := func(t *testing.T, path string, place func(c, keyBefore string)) (f *KeyFile, h *atRestHolder, c, keyBefore string) {
		t.Helper()
		f = createKeyFile(t, path)
		c, keyBefore = fileIDs(t, path).Current, readFile(t, path)
		h = newAtRestHolder(t, f.Sealer(), "settings/a")
		place(c, keyBefore)
		if err := f.rotate(t.Context()); err != nil {
			t.Fatalf("rotate: %v", err)
		}
		return reopen(t, f, path), h, c, keyBefore
	}
	adopted := map[string]func(t *testing.T, path, c, keyBefore string){
		"from before-C": func(t *testing.T, path, c, keyBefore string) {
			placeCopy(t, path, "before-"+c, keyBefore)
		},
		"from retired-C": func(t *testing.T, path, c, keyBefore string) {
			oldID, _ := recordIDs()
			placeCopy(t, path, "retired-"+c, keyBefore)
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "new "+c, "rotated 946684800", "ttl 0", "state done", "hook a"))
		},
	}
	for name, place := range adopted {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f, h, c, keyBefore := inProcess(t, path, func(c, keyBefore string) { place(t, path, c, keyBefore) })
			start := time.Now()
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
				t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
			}
			checkComplete(t, f, path, c, keyBefore, ceilSecond(start), ceilSecond(time.Now()), map[string]*atRestHolder{"a": h})
		})
	}
	refused := map[string]func(t *testing.T, path, c, keyBefore string){
		"no rotation directory": func(*testing.T, string, string, string) {},
		"no copy": func(t *testing.T, path, c, _ string) {
			oldID, _ := recordIDs()
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "new "+c, "rotated 946684800", "ttl 0", "state done", "hook a"))
		},
		"before-C holding another key": func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, "before-"+c, otherKeyFile(t))
		},
		"retired-C holding another key": func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, "retired-"+c, otherKeyFile(t))
		},
	}
	for name, place := range refused {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f, h, _, _ := inProcess(t, path, func(c, keyBefore string) { place(t, path, c, keyBefore) })
			before := treeState(t, path)
			code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
			if code != 1 || !strings.HasPrefix(errOut, "rotate-key: ErrRotationUnknown\n") {
				t.Errorf("exit %d, stderr %q; want 1 and ErrRotationUnknown", code, errOut)
			}
			checkTreeUnchanged(t, path, before)
			if h.reseals != 0 || len(h.pendings) != 0 {
				t.Errorf("the hook ran: %d counts, %d Reseals", len(h.pendings), h.reseals)
			}
		})
	}
}

// ttlLine is the record's ttl line's value.
var ttlLine = regexp.MustCompile(`(?m)^ttl (\d+)$`)

// recordedTTL returns the ttl line of the record beside the key file at
// path.
func recordedTTL(t *testing.T, path string) string {
	t.Helper()
	rec := readFile(t, filepath.Join(path+rotationSuffix, recordName))
	m := ttlLine.FindStringSubmatch(rec)
	if m == nil {
		t.Fatalf("record %q has no ttl line", rec)
	}
	return m[1]
}

// TestRotateKeyRecordsTTL checks that the record holds the offline key
// file's bound as its ttl line, in whole seconds rounded up, written when
// the record first names the new key: in a fresh run, a run resumed after
// a rotate with no new id recorded, and an adopted rotation; and that a
// check again under another bound keeps it.
func TestRotateKeyRecordsTTL(t *testing.T) {
	fresh := map[string]struct {
		opts []KeyFileOption
		want string
	}{
		"24 hours":   {[]KeyFileOption{WithLongestTTL(24 * time.Hour)}, "86400"},
		"sub-second": {[]KeyFileOption{WithLongestTTL(1500 * time.Millisecond)}, "2"},
		"none":       {nil, "0"},
	}
	for name, c := range fresh {
		t.Run("fresh "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path, c.opts...)
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
				t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
			}
			if got := recordedTTL(t, path); got != c.want {
				t.Errorf("ttl %s, want %s", got, c.want)
			}
		})
	}
	inProcess := map[string]func(t *testing.T, path, c, keyBefore string){
		"resumed after rotate": func(t *testing.T, path, c, keyBefore string) {
			placeCopy(t, path, "before-"+c, keyBefore)
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+c, "state rotating"))
		},
		"adopted": func(t *testing.T, path, c, keyBefore string) {
			placeCopy(t, path, "before-"+c, keyBefore)
		},
	}
	for name, place := range inProcess {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			c, keyBefore := fileIDs(t, path).Current, readFile(t, path)
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			place(t, path, c, keyBefore)
			if err := f.rotate(t.Context()); err != nil {
				t.Fatalf("rotate: %v", err)
			}
			f = reopen(t, f, path, WithLongestTTL(24*time.Hour))
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
				t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
			}
			if got := recordedTTL(t, path); got != "86400" {
				t.Errorf("ttl %s, want 86400", got)
			}
		})
	}
	t.Run("check again under another bound", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path, WithLongestTTL(24*time.Hour))
		h := newAtRestHolder(t, f.Sealer(), "settings/a")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
			t.Fatalf("rotation: exit %d, stderr %q; want 0", code, errOut)
		}
		f = reopen(t, f, path, WithLongestTTL(time.Hour))
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
			t.Fatalf("check again: exit %d, stderr %q; want 0", code, errOut)
		}
		if got := recordedTTL(t, path); got != "86400" {
			t.Errorf("ttl %s, want 86400", got)
		}
	})
}

// TestRotateKeyBeforeCopyLost checks that after rotate, a before-C removed
// or replaced by a file holding other key IDs answers exit 5
// ErrCopyMismatch naming the copy and writes nothing, and that with the
// copy put back the run completes.
func TestRotateKeyBeforeCopyLost(t *testing.T) {
	lost := map[string]func(t *testing.T, beforePath, afterPath string){
		"removed": func(t *testing.T, beforePath, _ string) {
			if err := os.Remove(beforePath); err != nil {
				t.Fatal(err)
			}
		},
		"holding both keys": func(t *testing.T, beforePath, afterPath string) {
			if err := os.WriteFile(beforePath, []byte(readFile(t, afterPath)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"holding another key": func(t *testing.T, beforePath, _ string) {
			if err := os.WriteFile(beforePath, []byte(otherKeyFile(t)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, lose := range lost {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			c, keyBefore := fileIDs(t, path).Current, readFile(t, path)
			start := time.Now()
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
				t.Fatalf("first run: exit %d, stderr %q; want 5", code, errOut)
			}
			f = reopen(t, f, path)
			rot := path + rotationSuffix
			beforePath := filepath.Join(rot, "before-"+c)
			lose(t, beforePath, filepath.Join(rot, "after-"+fileIDs(t, path).Current))
			was := treeState(t, path)
			code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
			if code != 5 || !strings.HasPrefix(errOut, "rotate-key: ErrCopyMismatch\n") || !strings.Contains(errOut, "before-"+c) {
				t.Errorf("exit %d, stderr %q; want 5 and ErrCopyMismatch naming before-%s", code, errOut, c)
			}
			checkTreeUnchanged(t, path, was)
			if h.reseals != 0 {
				t.Errorf("Reseal ran %d times, want none", h.reseals)
			}
			if err := os.WriteFile(beforePath, []byte(keyBefore), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
				t.Fatalf("put back: exit %d, stderr %q; want 0", code, errOut)
			}
			checkComplete(t, f, path, c, keyBefore, ceilSecond(start), ceilSecond(time.Now()), map[string]*atRestHolder{"a": h})
		})
	}
}

// TestRotateKeyCaseTable checks one case per row of docs/rotation.md's
// case table: the exit code, the sentinel stderr names, that the key file
// is unchanged on every refusal, and that rows 1, 7 and 10 and row 9's
// refusal write no byte anywhere.
func TestRotateKeyCaseTable(t *testing.T) {
	oldID, newID := recordIDs()
	// setup builds the case's key file at path and returns it, open, with
	// its hook's holder.
	type setup func(t *testing.T, path string) (*KeyFile, *atRestHolder)
	oneKey := func(place func(t *testing.T, path, c, keyFile string)) setup {
		return func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f := createKeyFile(t, path)
			place(t, path, fileIDs(t, path).Current, readFile(t, path))
			return f, newAtRestHolder(t, f.Sealer(), "settings/a")
		}
	}
	// stoppedAfterRotate is a run stopped inside its hook, after rotate.
	stoppedAfterRotate := func(edit func(t *testing.T, path string, ids KeyIDs)) setup {
		return func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f := createKeyFile(t, path)
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			if code, _, _ := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
				t.Fatalf("first run: exit %d, want 5", code)
			}
			edit(t, path, fileIDs(t, path))
			return reopen(t, f, path), h
		}
	}
	// retired is a completed rotation whose key file's retire landed, with
	// the record edited as edit says.
	retired := func(edit func(t *testing.T, path string, ids KeyIDs)) setup {
		return func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f, h := rotatedFile(t, path)
			ids := fileIDs(t, path)
			if err := f.retire(t.Context()); err != nil {
				t.Fatalf("retire: %v", err)
			}
			edit(t, path, ids)
			return f, h
		}
	}
	keep := func(*testing.T, string, KeyIDs) {}
	retiredRecord := func(t *testing.T, path string, ids KeyIDs) {
		placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+ids.Previous, "new "+ids.Current, "rotated 946684800", "ttl 0", "state retired", "hook a"))
	}
	retiredCopy := func(t *testing.T, path string, ids KeyIDs) {
		placeCopy(t, path, "retired-"+ids.Current, readFile(t, path))
	}
	cases := []struct {
		setup   setup
		name    string
		err     string
		exit    int
		noWrite bool
	}{
		{name: "1 no key", exit: 1, err: "ErrNoKey", noWrite: true, setup: func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "state rotating"))
			return openKeyless(t, path), &atRestHolder{values: map[string]string{}}
		}},
		{name: "2 no record", exit: 0, setup: oneKey(func(*testing.T, string, string, string) {})},
		{name: "2 done with new C", exit: 0, setup: oneKey(func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "new "+c, "rotated 946684800", "ttl 0", "state done", "hook a"))
		})},
		{name: "2 before-C holding other IDs", exit: 4, err: "ErrCopyMismatch", setup: oneKey(func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, "before-"+c, otherKeyFile(t))
		})},
		{name: "3 Rotate never landed", exit: 0, setup: oneKey(func(t *testing.T, path, c, keyFile string) {
			placeCopy(t, path, "before-"+c, keyFile)
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+c, "state rotating"))
		})},
		{name: "3 before-C holding other IDs", exit: 4, err: "ErrCopyMismatch", setup: oneKey(func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, "before-"+c, otherKeyFile(t))
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+c, "state rotating"))
		})},
		{name: "4 resume, new recorded", exit: 0, setup: stoppedAfterRotate(keep)},
		{name: "4 resume, no new recorded", exit: 0, setup: stoppedAfterRotate(func(t *testing.T, path string, ids KeyIDs) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+ids.Previous, "state rotating"))
		})},
		{name: "5 check again", exit: 0, setup: rotatedFile},
		{name: "6 after-N missing", exit: 0, setup: func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f, h := rotatedFile(t, path)
			if err := os.Remove(filepath.Join(path+rotationSuffix, "after-"+fileIDs(t, path).Current)); err != nil {
				t.Fatal(err)
			}
			return f, h
		}},
		{name: "7 resealed, retired-N missing", exit: 1, err: "ErrRetireUnfinished", noWrite: true, setup: retired(keep)},
		{name: "7 retired, retired-N missing", exit: 1, err: "ErrRetireUnfinished", noWrite: true, setup: retired(retiredRecord)},
		{name: "8 resealed, retired-N present", exit: 0, setup: retired(retiredCopy)},
		{name: "8 retired, retired-N present", exit: 0, setup: retired(func(t *testing.T, path string, ids KeyIDs) {
			retiredRecord(t, path, ids)
			retiredCopy(t, path, ids)
		})},
		{name: "9 adopted", exit: 0, setup: func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f := createKeyFile(t, path)
			placeCopy(t, path, "before-"+fileIDs(t, path).Current, readFile(t, path))
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			if err := f.rotate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return reopen(t, f, path), h
		}},
		{name: "9 no copy", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: func(t *testing.T, path string) (*KeyFile, *atRestHolder) {
			f := createKeyFile(t, path)
			h := newAtRestHolder(t, f.Sealer(), "settings/a")
			if err := f.rotate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return reopen(t, f, path), h
		}},
		{name: "10 one key, a record of other keys", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: oneKey(func(t *testing.T, path, _, _ string) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "new "+newID, "rotated 946684800", "ttl 0", "state resealed", "hook a"))
		})},
		{name: "10 one key, rotating with a new key", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: oneKey(func(t *testing.T, path, c, _ string) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+c, "new "+newID, "rotated 946684800", "ttl 0", "state rotating"))
		})},
		{name: "10 one key, rotating of another key", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: oneKey(func(t *testing.T, path, _, _ string) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "state rotating"))
		})},
		{name: "10 two keys, rotating of another old key", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: stoppedAfterRotate(func(t *testing.T, path string, ids KeyIDs) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+oldID, "new "+ids.Current, "rotated 946684800", "ttl 0", "state rotating"))
		})},
		{name: "10 two keys, the record's reversed", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: stoppedAfterRotate(func(t *testing.T, path string, ids KeyIDs) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+ids.Current, "new "+ids.Previous, "rotated 946684800", "ttl 0", "state rotating"))
		})},
		{name: "10 two keys, resealed of other keys", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: stoppedAfterRotate(func(t *testing.T, path string, ids KeyIDs) {
			placeCopy(t, path, recordName, recordText("sealed rotation 1", "old "+ids.Previous, "new "+newID, "rotated 946684800", "ttl 0", "state resealed", "hook a"))
		})},
		{name: "10 undecodable record", exit: 1, err: "ErrRotationUnknown", noWrite: true, setup: oneKey(func(t *testing.T, path, _, _ string) {
			placeCopy(t, path, recordName, "sealed rotation 2\n")
		})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f, h := c.setup(t, path)
			keyFile, tree := statePath(t, path), treeState(t, path)
			code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
			if code != c.exit {
				t.Errorf("exit %d, stderr %q; want %d", code, errOut, c.exit)
			}
			switch {
			case c.err == "" && errOut != "":
				t.Errorf("stderr %q, want nothing", errOut)
			case c.err != "" && !strings.HasPrefix(errOut, "rotate-key: "+c.err+"\n"):
				t.Errorf("stderr %q, want %s", errOut, c.err)
			}
			if c.exit != 0 {
				checkUnchanged(t, path, keyFile)
			}
			if c.noWrite {
				checkTreeUnchanged(t, path, tree)
			}
		})
	}
	t.Run("6 takes the copy alone", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f, h := rotatedFile(t, path)
		after := filepath.Join(path+rotationSuffix, "after-"+fileIDs(t, path).Current)
		if err := os.Remove(after); err != nil {
			t.Fatal(err)
		}
		reseals, counts := h.reseals, len(h.pendings)
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()}); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		if got, want := readFile(t, after), readFile(t, path); got != want {
			t.Errorf("after-N = %q, want the key file %q", got, want)
		}
		if h.reseals != reseals || len(h.pendings) != counts {
			t.Error("the hook ran")
		}
	})
}
