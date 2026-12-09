//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package sealed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const holderPurpose Purpose = "example/holder"

// atRestHolder is a holder's store in memory: SealAtRest values on the key
// file's own Sealer, by reference. Its hook judges each value with
// in.Sealer as ResealPending's doc says, and records every count and
// every Reseal's answer.
type atRestHolder struct {
	values   map[string]string
	pendings []ResealPending
	counts   []int
	reseals  int
}

func newAtRestHolder(t *testing.T, s *Sealer, refs ...string) *atRestHolder {
	t.Helper()
	h := &atRestHolder{values: map[string]string{}}
	for _, ref := range refs {
		v, err := s.SealAtRest(holderPurpose, []byte(ref))
		if err != nil {
			t.Fatalf("SealAtRest: %v", err)
		}
		h.values[ref] = v
	}
	return h
}

func (h *atRestHolder) hook() ResealHook { return ResealHook{Pending: h.pending, Reseal: h.reseal} }

func (h *atRestHolder) pending(_ context.Context, in ResealInput) (ResealPending, error) {
	var p ResealPending
	for _, ref := range slices.Sorted(maps.Keys(h.values)) {
		_, cur, err := in.Sealer.OpenAtRest(holderPurpose, h.values[ref])
		switch {
		case err != nil:
			p.Unopenable = append(p.Unopenable, ref)
		case !cur:
			p.Stale++
		}
	}
	h.pendings = append(h.pendings, p)
	return p, nil
}

func (h *atRestHolder) reseal(_ context.Context, in ResealInput) (int, error) {
	h.reseals++
	n := 0
	for ref, v := range h.values {
		plain, cur, err := in.Sealer.OpenAtRest(holderPurpose, v)
		if err != nil || cur {
			continue
		}
		nv, err := in.Sealer.SealAtRest(holderPurpose, plain)
		if err != nil {
			return n, err
		}
		h.values[ref] = nv
		n++
	}
	h.counts = append(h.counts, n)
	return n, nil
}

// checkAllCurrent checks that every value of h opens under s with current
// true.
func (h *atRestHolder) checkAllCurrent(t *testing.T, s *Sealer) {
	t.Helper()
	for ref, v := range h.values {
		if p, cur, err := s.OpenAtRest(holderPurpose, v); err != nil || !cur || string(p) != ref {
			t.Errorf("value %s opens %q, %v, %v; want %q, current", ref, p, cur, err, ref)
		}
	}
}

// runRotate runs the command on f and hooks with args, and returns its
// exit code, stdout and stderr.
func runRotate(t *testing.T, f *KeyFile, hooks map[string]ResealHook, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = RunRotateKey(t.Context(), RotateInput{KeyFile: f, Hooks: hooks}, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// fileIDs reads the key ids of the key file at path from its text, as
// docs/format.md lays it out: a version line, then "current <id> <key>"
// and, between a rotation and a retire, "previous <id> <key>".
func fileIDs(t *testing.T, path string) KeyIDs {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the key file: %v", err)
	}
	var ids KeyIDs
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")[1:] {
		f := strings.Fields(line)
		switch f[0] {
		case "current":
			ids.Current = f[1]
		case "previous":
			ids.Previous = f[1]
		}
	}
	return ids
}

// reopen closes f and opens the key file at path again, as the next run's
// process would.
func reopen(t *testing.T, f *KeyFile, path string, opts ...KeyFileOption) *KeyFile {
	t.Helper()
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return openKeyFile(t, path, opts...)
}

// readFile returns the bytes at path, failing the test where none are.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return string(b)
}

// checkNoRotationDir checks that no rotation directory was made beside
// the key file at path.
func checkNoRotationDir(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path + ".rotation"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat of the rotation directory = %v; want nothing written", err)
	}
}

// failing is a hook whose Reseal answers an error, leaving a run after
// rotate landed (row 4 next).
func failing() ResealHook {
	return ResealHook{
		Pending: func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{}, nil },
		Reseal:  func(context.Context, ResealInput) (int, error) { return 0, errors.New("marker-7d1c") },
	}
}

// TestRotateKeyUsageAndMisuse checks that any argument and each wiring
// fault answer exit 2 with ErrMisuse before any read, and that a 257-byte
// qualified name, a namespace ID, "." and a table ID of 128 bytes each, is
// accepted.
func TestRotateKeyUsageAndMisuse(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	called := false
	ok := ResealHook{
		Pending: func(context.Context, ResealInput) (ResealPending, error) { called = true; return ResealPending{}, nil },
		Reseal:  func(context.Context, ResealInput) (int, error) { called = true; return 0, nil },
	}
	cases := map[string]struct {
		in   RotateInput
		args []string
	}{
		"an argument":       {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": ok}}, []string{"--retire"}},
		"an empty argument": {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": ok}}, []string{""}},
		"nil KeyFile":       {RotateInput{Hooks: map[string]ResealHook{"a": ok}}, nil},
		"empty Hooks":       {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{}}, nil},
		"nil Hooks":         {RotateInput{KeyFile: f}, nil},
		"nil Pending":       {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": {Reseal: ok.Reseal}}}, nil},
		"nil Reseal":        {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": {Pending: ok.Pending}}}, nil},
		"empty name":        {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"": ok}}, nil},
		"258 bytes":         {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{strings.Repeat("a", 258): ok}}, nil},
		"upper case":        {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"Settings": ok}}, nil},
		"a space":           {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a b": ok}}, nil},
		"a non-ASCII byte":  {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"caf\u00e9": ok}}, nil},
		"one bad of two":    {RotateInput{KeyFile: f, Hooks: map[string]ResealHook{"a": ok, "b:c": ok}}, nil},
	}
	before := statePath(t, path)
	t.Run("refused", func(t *testing.T) {
		stubOpenRegularNoFollow(t, func(*os.Root, string) (*os.File, os.FileInfo, error) {
			t.Error("a file was opened")
			return nil, nil, fs.ErrNotExist
		})
		for name, c := range cases {
			var out, errOut bytes.Buffer
			code := RunRotateKey(t.Context(), c.in, c.args, &out, &errOut)
			if code != 2 || !strings.HasPrefix(errOut.String(), "rotate-key: ErrMisuse\n") || out.Len() != 0 {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2 and ErrMisuse on stderr", name, code, out.String(), errOut.String())
			}
		}
	})
	if called {
		t.Error("a hook ran")
	}
	checkUnchanged(t, path, before)
	checkNoRotationDir(t, path)
	t.Run("257 bytes", func(t *testing.T) {
		name := strings.Repeat("n", 128) + "." + strings.Repeat("t", 128)
		if len(name) != 257 {
			t.Fatalf("name is %d bytes", len(name))
		}
		h := newAtRestHolder(t, f.Sealer(), "x")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{name: h.hook()}); code != 0 {
			t.Errorf("exit %d, stderr %q; want 0", code, errOut)
		}
	})
}

// TestRotateKeyFresh checks a fresh rotation from a key file holding {C}:
// exit 0; before-C holds {C} and the key file's bytes before, after-N
// holds {N, C} and its bytes after; every hook's Reseal ran once and its
// last count is zero; and the record reads resealed, in docs/format.md's
// grammar, with the hooks in name order and the rotation time rounded up.
func TestRotateKeyFresh(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	c := fileIDs(t, path).Current
	keyBefore := readFile(t, path)
	settings := newAtRestHolder(t, f.Sealer(), "settings/a", "settings/b")
	accounts := newAtRestHolder(t, f.Sealer(), "user/1")
	start := time.Now()
	code, out, errOut := runRotate(t, f, map[string]ResealHook{"product.settings": settings.hook(), "accounts.users": accounts.hook()})
	end := time.Now()
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q; want 0 and nothing", code, errOut)
	}
	ids := fileIDs(t, path)
	if ids.Previous != c || ids.Current == "" || ids.Current == c {
		t.Fatalf("key file ids = %+v; want a new current and previous %s", ids, c)
	}
	rot := path + ".rotation"
	if got := readFile(t, filepath.Join(rot, "before-"+c)); got != keyBefore {
		t.Errorf("before-C = %q, want the key file before %q", got, keyBefore)
	}
	if got, want := readFile(t, filepath.Join(rot, "after-"+ids.Current)), readFile(t, path); got != want {
		t.Errorf("after-N = %q, want the key file after %q", got, want)
	}
	if got := fileIDs(t, filepath.Join(rot, "before-"+c)); got != (KeyIDs{Current: c}) {
		t.Errorf("before-C holds %+v, want {%s}", got, c)
	}
	if got := fileIDs(t, filepath.Join(rot, "after-"+ids.Current)); got != ids {
		t.Errorf("after-N holds %+v, want %+v", got, ids)
	}
	for name, h := range map[string]*atRestHolder{"settings": settings, "accounts": accounts} {
		if h.reseals != 1 {
			t.Errorf("%s: Reseal ran %d times, want once", name, h.reseals)
		}
		if last := h.pendings[len(h.pendings)-1]; last.Stale != 0 || len(last.Unopenable) != 0 {
			t.Errorf("%s: last count = %+v, want zero", name, last)
		}
		h.checkAllCurrent(t, f.Sealer())
	}
	rec := readFile(t, filepath.Join(rot, "record"))
	m := regexp.MustCompile(`(?m)^rotated (\d+)$`).FindStringSubmatch(rec)
	if m == nil {
		t.Fatalf("record %q has no rotated line", rec)
	}
	rotated, _ := strconv.ParseInt(m[1], 10, 64)
	if lo, hi := ceilSecond(start), ceilSecond(end); rotated < lo || rotated > hi {
		t.Errorf("rotated %d, want within %d to %d", rotated, lo, hi)
	}
	want := fmt.Sprintf("sealed rotation 1\nold %s\nnew %s\nrotated %d\nttl 0\nstate resealed\nhook accounts.users\nhook product.settings\n", c, ids.Current, rotated)
	if rec != want {
		t.Errorf("record = %q, want %q", rec, want)
	}
	if !strings.Contains(out, "before-"+c) || !strings.Contains(out, "after-"+ids.Current) {
		t.Errorf("stdout %q does not name both copies", out)
	}
}

// ceilSecond is t's Unix second rounded up.
func ceilSecond(t time.Time) int64 {
	if t.Nanosecond() != 0 {
		return t.Unix() + 1
	}
	return t.Unix()
}

// TestRotateKeyNeverRetires checks that after exit 0 the key file holds
// both key ids, and that neither a run again nor any argument retires the
// previous key.
func TestRotateKeyNeverRetires(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	c := fileIDs(t, path).Current
	old, err := f.Sealer().SealAtRest(holderPurpose, []byte("kept"))
	if err != nil {
		t.Fatal(err)
	}
	h := newAtRestHolder(t, f.Sealer(), "x")
	hooks := map[string]ResealHook{"a": h.hook()}
	for i, args := range [][]string{nil, nil, {"retire"}, {"--retire"}, nil} {
		code, _, errOut := runRotate(t, f, hooks, args...)
		if want := map[bool]int{true: 0, false: 2}[args == nil]; code != want {
			t.Errorf("run %d: exit %d, stderr %q; want %d", i, code, errOut, want)
		}
		if ids := fileIDs(t, path); ids.Previous != c {
			t.Fatalf("run %d: key file ids = %+v; want previous %s kept", i, ids, c)
		}
		f = reopen(t, f, path)
	}
	if _, cur, err := f.Sealer().OpenAtRest(holderPurpose, old); err != nil || cur {
		t.Errorf("a value under the previous key opens %v, %v; want current false", cur, err)
	}
	entries, err := os.ReadDir(path + ".rotation")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "retired-") {
			t.Errorf("the rotation directory holds %s", e.Name())
		}
	}
}

// TestRotateKeyRefusesUnopenable checks that a hook listing two values that
// open under no key stops a fresh run with exit 1 before any copy, record
// or key write, stderr naming both references, escaped, and the fix; on a
// run after rotate landed (row 4) it answers exit 5 with the key file still
// holding both keys.
func TestRotateKeyRefusesUnopenable(t *testing.T) {
	stray := New(k3)
	unopenable := func(t *testing.T, s *Sealer) *atRestHolder {
		h := newAtRestHolder(t, s, "settings/a")
		for _, ref := range []string{"settings/token", "user\x07id"} {
			v, err := stray.SealAtRest(holderPurpose, []byte(ref))
			if err != nil {
				t.Fatal(err)
			}
			h.values[ref] = v
		}
		return h
	}
	checkNamed := func(t *testing.T, errOut string) {
		t.Helper()
		for _, want := range []string{"ErrUnopenable", `"settings/token"`, `"user\aid"`, "clear each"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("stderr %q does not hold %q", errOut, want)
			}
		}
		if strings.Contains(errOut, "\x07") {
			t.Errorf("stderr %q holds a raw control byte", errOut)
		}
	}
	t.Run("fresh", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		before := statePath(t, path)
		h := unopenable(t, f.Sealer())
		code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
		if code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
		checkNamed(t, errOut)
		checkUnchanged(t, path, before)
		checkNoRotationDir(t, path)
		if h.reseals != 0 {
			t.Errorf("Reseal ran %d times, want none", h.reseals)
		}
	})
	t.Run("after Rotate", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		h := unopenable(t, f.Sealer())
		delete(h.values, "settings/token")
		delete(h.values, "user\x07id")
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
			t.Fatalf("first run: exit %d, stderr %q; want 5", code, errOut)
		}
		f = reopen(t, f, path)
		h = unopenable(t, f.Sealer())
		code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
		if code != 5 {
			t.Errorf("exit %d, want 5", code)
		}
		checkNamed(t, errOut)
		if ids := fileIDs(t, path); ids.Previous == "" {
			t.Errorf("key file ids = %+v; want both keys kept", ids)
		}
		if h.reseals != 0 {
			t.Errorf("Reseal ran %d times, want none", h.reseals)
		}
	})
}

// docFile is a settingstore-shaped holder's file: its document's sealed
// secrets by settings path.
type docFile struct{ secrets map[string]string }

// docStore is a Store opened over a docFile: its open records which
// secrets opened with current false, per-open state as settingstore's
// Stale is.
type docStore struct {
	file  *docFile
	stale []string
}

func openDoc(file *docFile, s *Sealer) *docStore {
	st := &docStore{file: file}
	for _, path := range slices.Sorted(maps.Keys(file.secrets)) {
		if _, cur, err := s.OpenAtRest(holderPurpose, file.secrets[path]); err == nil && !cur {
			st.stale = append(st.stale, path)
		}
	}
	return st
}

func (st *docStore) reseal(s *Sealer) (int, error) {
	for _, path := range st.stale {
		p, _, err := s.OpenAtRest(holderPurpose, st.file.secrets[path])
		if err != nil {
			return 0, err
		}
		if st.file.secrets[path], err = s.SealAtRest(holderPurpose, p); err != nil {
			return 0, err
		}
	}
	n := len(st.stale)
	st.stale = nil
	return n, nil
}

// TestRotateKeyHookCachedBeforeRotate checks the hook contract's "opens
// inside each call": a settingstore-shaped hook built before the rotation
// that opens its Store in each call leaves every secret current at exit 0,
// while one that keeps the Store it opened when built counts zero with
// every secret still under the old key, which the first case's assertion
// catches.
func TestRotateKeyHookCachedBeforeRotate(t *testing.T) {
	stale := func(file *docFile, s *Sealer) int { return len(openDoc(file, s).stale) }
	newFile := func(t *testing.T, s *Sealer) *docFile {
		file := &docFile{secrets: map[string]string{}}
		for _, p := range []string{"forge/token", "smtp/password"} {
			v, err := s.SealAtRest(holderPurpose, []byte(p))
			if err != nil {
				t.Fatal(err)
			}
			file.secrets[p] = v
		}
		return file
	}
	t.Run("opens per call", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		file := newFile(t, f.Sealer())
		hook := ResealHook{
			Pending: func(_ context.Context, in ResealInput) (ResealPending, error) {
				return ResealPending{Stale: len(openDoc(file, in.Sealer).stale)}, nil
			},
			Reseal: func(_ context.Context, in ResealInput) (int, error) {
				return openDoc(file, in.Sealer).reseal(in.Sealer)
			},
		}
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"product.settings": hook}); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		if n := stale(file, f.Sealer()); n != 0 {
			t.Errorf("%d secrets still under the old key, want none", n)
		}
	})
	t.Run("kept open misses stale", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		file := newFile(t, f.Sealer())
		kept := openDoc(file, f.Sealer())
		hook := ResealHook{
			Pending: func(context.Context, ResealInput) (ResealPending, error) {
				return ResealPending{Stale: len(kept.stale)}, nil
			},
			Reseal: func(_ context.Context, in ResealInput) (int, error) { return kept.reseal(in.Sealer) },
		}
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"product.settings": hook}); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		if n := stale(file, f.Sealer()); n != 2 {
			t.Errorf("%d secrets under the old key, want 2: the kept Store saw none", n)
		}
	})
}

// TestRotateKeyExpiringDoesNotBlock checks that a holder's unexpired Seal
// value and its expired one not yet purged never stop a fresh run: exit 0,
// its counts never include them, and its Reseal leaves both as they were.
func TestRotateKeyExpiringDoesNotBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path, WithLongestTTL(time.Hour))
		s := f.Sealer()
		live, err := s.Seal(holderPurpose, []byte("session"), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		expired, err := s.Seal(holderPurpose, []byte("flow"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		h := newAtRestHolder(t, s, "settings/a")
		code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": h.hook()})
		if code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
		}
		for _, p := range h.pendings {
			if p.Stale != 0 && p.Stale != 1 || len(p.Unopenable) != 0 {
				t.Errorf("count %+v includes an expiring value", p)
			}
		}
		if p, cur, err := f.Sealer().Open(holderPurpose, live); err != nil || cur || string(p) != "session" {
			t.Errorf("the unexpired value opens %q, %v, %v; want session under the previous key", p, cur, err)
		}
		if _, _, err := f.Sealer().Open(holderPurpose, expired); !errors.Is(err, ErrExpired) {
			t.Errorf("the expired value opens with %v, want ErrExpired", err)
		}
	})
}

const holderLabel Label = "example/totp"

// subkeyHolder is a holder of SealAtRest values on a Subkey of the key
// file, judged by two subkeys as ResealPending's doc says.
type subkeyHolder struct {
	values   map[string]string
	pendings []ResealPending
}

func subkeySealers(t *testing.T, in ResealInput) (live, before *Sealer) {
	t.Helper()
	l, err := derivedBytes(in.Sealer, holderLabel)
	if err != nil {
		t.Fatalf("Subkey: %v", err)
	}
	b, err := derivedBytes(in.Before, holderLabel)
	if err != nil {
		t.Fatalf("Before.Subkey: %v", err)
	}
	return New(l), New(b)
}

func (h *subkeyHolder) hook(t *testing.T) ResealHook {
	pending := func(_ context.Context, in ResealInput) (ResealPending, error) {
		live, before := subkeySealers(t, in)
		var p ResealPending
		for ref, v := range h.values {
			if _, _, err := live.OpenAtRest(holderPurpose, v); err == nil {
				continue
			}
			if _, _, err := before.OpenAtRest(holderPurpose, v); err == nil {
				p.Stale++
				continue
			}
			p.Unopenable = append(p.Unopenable, ref)
		}
		h.pendings = append(h.pendings, p)
		return p, nil
	}
	return ResealHook{
		Pending: pending,
		Reseal: func(ctx context.Context, in ResealInput) (int, error) {
			if _, err := pending(ctx, in); err != nil {
				return 0, err
			}
			live, before := subkeySealers(t, in)
			n := 0
			for ref, v := range h.values {
				p, _, err := before.OpenAtRest(holderPurpose, v)
				if _, _, lerr := live.OpenAtRest(holderPurpose, v); lerr == nil || err != nil {
					continue
				}
				if h.values[ref], err = live.SealAtRest(holderPurpose, p); err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		},
	}
}

// TestRotateKeySubkeyHolder checks a holder on a Subkey: the pre-check
// counts nothing stale or unopenable, its count after rotate (taken at the
// start of its Reseal) is one stale value and none unopenable, the run
// exits 0, and the value then opens under the new key's subkey.
func TestRotateKeySubkeyHolder(t *testing.T) {
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path)
	sub, err := derivedBytes(f.Sealer(), holderLabel)
	if err != nil {
		t.Fatal(err)
	}
	v, err := New(sub).SealAtRest(holderPurpose, []byte("totp"))
	if err != nil {
		t.Fatal(err)
	}
	h := &subkeyHolder{values: map[string]string{"user/1": v}}
	code, _, errOut := runRotate(t, f, map[string]ResealHook{"accounts.totp": h.hook(t)})
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
	}
	if len(h.pendings) < 2 {
		t.Fatalf("Pending ran %d times, want the pre-check and the Reseal's", len(h.pendings))
	}
	if p := h.pendings[0]; p.Stale != 0 || len(p.Unopenable) != 0 {
		t.Errorf("pre-check count = %+v, want zero", p)
	}
	if p := h.pendings[1]; p.Stale != 1 || len(p.Unopenable) != 0 {
		t.Errorf("count after rotate = %+v, want one stale", p)
	}
	newSub, err := derivedBytes(f.Sealer(), holderLabel)
	if err != nil {
		t.Fatal(err)
	}
	if p, _, err := New(newSub).OpenAtRest(holderPurpose, h.values["user/1"]); err != nil || string(p) != "totp" {
		t.Errorf("value under the new subkey opens %q, %v; want totp", p, err)
	}
}

// subkeyPair is the subkeys of a ResealInput's Before and Sealer.
type subkeyPair struct{ before, live [32]byte }

func pairOf(t *testing.T, in ResealInput) subkeyPair {
	t.Helper()
	b, err := derivedBytes(in.Before, holderLabel)
	if err != nil {
		t.Fatalf("Before.Subkey: %v", err)
	}
	l, err := derivedBytes(in.Sealer, holderLabel)
	if err != nil {
		t.Fatalf("Sealer.Subkey: %v", err)
	}
	return subkeyPair{before: b, live: l}
}

// TestRotateKeyBeforeIsOldKey checks that a subkey holder takes the old
// subkey from in.Before: in the Reseal of a fresh run (row 2) and of a
// resume after rotate (row 4), in.Before's subkey is the pre-rotation key
// file's and in.Sealer's the new key's; in the fresh run's pre-check the
// two are equal.
func TestRotateKeyBeforeIsOldKey(t *testing.T) {
	recording := func(t *testing.T, pending, reseal *[]subkeyPair) ResealHook {
		return ResealHook{
			Pending: func(_ context.Context, in ResealInput) (ResealPending, error) {
				*pending = append(*pending, pairOf(t, in))
				return ResealPending{}, nil
			},
			Reseal: func(_ context.Context, in ResealInput) (int, error) {
				*reseal = append(*reseal, pairOf(t, in))
				return 0, nil
			},
		}
	}
	for _, resumed := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "resumed"}[resumed], func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			oldSub, err := derivedBytes(f.Sealer(), holderLabel)
			if err != nil {
				t.Fatal(err)
			}
			if resumed {
				if code, _, _ := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
					t.Fatalf("first run: exit %d, want 5", code)
				}
				f = reopen(t, f, path)
			}
			var pending, reseal []subkeyPair
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": recording(t, &pending, &reseal)}); code != 0 {
				t.Fatalf("exit %d, stderr %q; want 0", code, errOut)
			}
			newSub, err := derivedBytes(f.Sealer(), holderLabel)
			if err != nil {
				t.Fatal(err)
			}
			if newSub == oldSub {
				t.Fatal("the new key's subkey equals the old key's")
			}
			if len(reseal) != 1 || reseal[0] != (subkeyPair{before: oldSub, live: newSub}) {
				t.Errorf("Reseal's subkeys = %x; want before the old key's, live the new key's", reseal)
			}
			if !resumed && (len(pending) == 0 || pending[0] != (subkeyPair{before: oldSub, live: oldSub})) {
				t.Errorf("pre-check subkeys = %x; want both the old key's", pending)
			}
		})
	}
}

// TestRotateKeyResealIncomplete checks the completion check and a hook's
// faults: a hook whose count stays above zero after its Reseal answers exit
// 5 naming it, and a run with the hook fixed completes; a hook's error or a
// negative count answers exit 4 with nothing written before rotate, and
// exit 5 after it; stderr never holds the hook's error text.
func TestRotateKeyResealIncomplete(t *testing.T) {
	const marker = "marker-7d1c"
	t.Run("stays stale", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		stuck := ResealHook{
			Pending: func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{Stale: 1}, nil },
			Reseal:  func(context.Context, ResealInput) (int, error) { return 0, nil },
		}
		h := newAtRestHolder(t, f.Sealer(), "x")
		code, _, errOut := runRotate(t, f, map[string]ResealHook{"good": h.hook(), "stuck": stuck})
		if code != 5 || !strings.Contains(errOut, "ErrResealIncomplete") || !strings.Contains(errOut, "stuck") || strings.Contains(errOut, "good") {
			t.Errorf("exit %d, stderr %q; want 5 naming stuck alone", code, errOut)
		}
		f = reopen(t, f, path)
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"good": h.hook(), "stuck": failing()}); code != 5 {
			t.Errorf("a failing Reseal: exit %d, stderr %q; want 5", code, errOut)
		}
		f = reopen(t, f, path)
		fixed := newAtRestHolder(t, f.Sealer())
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"good": h.hook(), "stuck": fixed.hook()}); code != 0 {
			t.Errorf("fixed: exit %d, stderr %q; want 0", code, errOut)
		}
		h.checkAllCurrent(t, f.Sealer())
	})
	before := map[string]func(context.Context, ResealInput) (ResealPending, error){
		"an error":       func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{}, errors.New(marker) },
		"negative count": func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{Stale: -1}, nil },
	}
	for name, pending := range before {
		t.Run("pre-check "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			was := statePath(t, path)
			code, _, errOut := runRotate(t, f, map[string]ResealHook{"bad": {Pending: pending, Reseal: failing().Reseal}})
			if code != 4 || !strings.Contains(errOut, "bad") || strings.Contains(errOut, marker) {
				t.Errorf("exit %d, stderr %q; want 4 naming the hook, not its error", code, errOut)
			}
			checkUnchanged(t, path, was)
			checkNoRotationDir(t, path)
		})
		t.Run("completion "+name, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			resealed := false
			hook := ResealHook{
				Pending: func(ctx context.Context, in ResealInput) (ResealPending, error) {
					if resealed {
						return pending(ctx, in)
					}
					return ResealPending{}, nil
				},
				Reseal: func(context.Context, ResealInput) (int, error) { resealed = true; return 0, nil },
			}
			code, _, errOut := runRotate(t, f, map[string]ResealHook{"bad": hook})
			if code != 5 || !strings.Contains(errOut, "bad") || strings.Contains(errOut, marker) {
				t.Errorf("exit %d, stderr %q; want 5 naming the hook, not its error", code, errOut)
			}
		})
	}
	t.Run("Reseal negative count", func(t *testing.T) {
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		hook := ResealHook{
			Pending: func(context.Context, ResealInput) (ResealPending, error) { return ResealPending{}, nil },
			Reseal:  func(context.Context, ResealInput) (int, error) { return -1, nil },
		}
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{"bad": hook}); code != 5 || strings.Contains(errOut, marker) {
			t.Errorf("exit %d, stderr %q; want 5", code, errOut)
		}
	})
}
