package sealed

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestRetireRefusal checks RetireRefusalError against the refusal table in
// docs/rotation.md: each sentinel's wire code, errors.Is and errors.As
// through a wrap, and an Error text that carries every fact.
func TestRetireRefusal(t *testing.T) {
	codes := []struct {
		err  error
		code string
	}{
		{ErrNoRotation, "key_no_rotation"},
		{ErrRotationIncomplete, "key_rotation_incomplete"},
		{ErrCopyMismatch, "key_copy_mismatch"},
		{ErrRetireWait, "key_retire_wait"},
		{ErrValuesPending, "key_values_pending"},
	}
	for _, c := range codes {
		t.Run(c.code, func(t *testing.T) {
			r := &RetireRefusalError{Err: c.err}
			if got := r.Code(); got != c.code {
				t.Errorf("Code() = %q, want %q", got, c.code)
			}
			wrapped := fmt.Errorf("admin: %w", r)
			if !errors.Is(wrapped, c.err) {
				t.Errorf("errors.Is(wrapped, %v) = false", c.err)
			}
			for _, o := range codes {
				if o.err != c.err && errors.Is(wrapped, o.err) {
					t.Errorf("errors.Is(wrapped, %v) = true for a refusal of %v", o.err, c.err)
				}
			}
			var got *RetireRefusalError
			if !errors.As(wrapped, &got) || got != r {
				t.Errorf("errors.As(wrapped) = %v, want the refusal", got)
			}
		})
	}
	t.Run("other", func(t *testing.T) {
		for _, err := range []error{nil, ErrNoKey, ErrMisuse} {
			if got := (&RetireRefusalError{Err: err}).Code(); got != "" {
				t.Errorf("Code() of a refusal of %v = %q, want empty", err, got)
			}
		}
		if (&RetireRefusalError{}).Error() == "" {
			t.Error("zero RetireRefusalError's Error() is empty")
		}
	})
	t.Run("facts", func(t *testing.T) {
		cur, prev := recordIDs()
		at := time.Date(2026, 12, 8, 15, 4, 5, 0, time.UTC)
		r := &RetireRefusalError{
			Err: ErrValuesPending, Current: cur, Previous: prev, NotBefore: at,
			Pending: []HolderCount{{Holder: "accounts.users", Count: 2}, {Holder: "product.settings", Count: -1}},
		}
		msg := r.Error()
		for _, want := range []string{ErrValuesPending.Error(), cur, prev, "2026-12-08T15:04:05Z", "accounts.users", " 2", "product.settings", " -1"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, missing %q", msg, want)
			}
		}
	})
	t.Run("copy", func(t *testing.T) {
		cur, prev := recordIDs()
		for _, copyName := range []string{"before", "after", "retired"} {
			msg := (&RetireRefusalError{Err: ErrCopyMismatch, Current: cur, Previous: prev, Copy: copyName}).Error()
			for _, want := range []string{ErrCopyMismatch.Error(), cur, prev, copyName} {
				if !strings.Contains(msg, want) {
					t.Errorf("Error() = %q, missing %q", msg, want)
				}
			}
		}
	})
}

// retireFixture is a key file whose rotation rotate-key completed from old
// key c to new key n, with one atRestHolder per hook name, opened again as
// the app's start after the rotation opens it. old is a SealAtRest value
// sealed under c that no holder keeps.
type retireFixture struct {
	f       *KeyFile
	holders map[string]*atRestHolder
	path    string
	c, n    string
	old     string
	rotated int64
}

// rotatedForRetire is rotatedWithTTL with no bound declared, offline or
// live.
func rotatedForRetire(t *testing.T, names ...string) *retireFixture {
	t.Helper()
	return rotatedWithTTL(t, 0, 0, names...)
}

// rotatedWithTTL is a retireFixture whose rotation ran on a key file opened
// with the bound offline, and whose app opened it again with live.
func rotatedWithTTL(t *testing.T, offline, live time.Duration, names ...string) *retireFixture {
	t.Helper()
	path := filepath.Join(privateDir(t), "sealing.key")
	f := createKeyFile(t, path, WithLongestTTL(offline))
	c := fileIDs(t, path).Current
	old, err := f.Sealer().SealAtRest(holderPurpose, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	holders := map[string]*atRestHolder{}
	hooks := map[string]ResealHook{}
	for _, name := range names {
		holders[name] = newAtRestHolder(t, f.Sealer(), "settings/"+name)
		hooks[name] = holders[name].hook()
	}
	if code, _, errOut := runRotate(t, f, hooks); code != 0 {
		t.Fatalf("rotation: exit %d, stderr %q; want 0", code, errOut)
	}
	f = reopen(t, f, path, WithLongestTTL(live))
	m := rotatedTimes.FindStringSubmatch(readFile(t, path+rotationSuffix+"/record"))
	if m == nil {
		t.Fatal("the record has no rotated line")
	}
	rotated, _ := strconv.ParseInt(m[1], 10, 64)
	return &retireFixture{f: f, holders: holders, path: path, c: c, n: fileIDs(t, path).Current, old: old, rotated: rotated}
}

// counts returns a count per holder of fx, each judging its values with
// in.Sealer as PendingCount's doc says.
func (fx *retireFixture) counts() map[string]PendingCount {
	counts := map[string]PendingCount{}
	for name, h := range fx.holders {
		counts[name] = func(ctx context.Context, in ResealInput) (int, error) {
			p, err := h.pending(ctx, in)
			return p.Stale, err
		}
	}
	return counts
}

func (fx *retireFixture) input() RetireInput {
	return RetireInput{KeyFile: fx.f, Pending: fx.counts()}
}

func (fx *retireFixture) rotationPath(name string) string {
	return filepath.Join(fx.path+rotationSuffix, name)
}

// pastWait advances a bubble's clock past a rotation time rounded up to its
// second, and past a one-second bound from it.
func pastWait() { time.Sleep(2 * time.Second) }

// checkRetireRefusal checks that err is a *RetireRefusalError for sentinel with
// wire code code, carrying fx's live key IDs.
func checkRetireRefusal(t *testing.T, err, sentinel error, code string, live KeyIDs) *RetireRefusalError {
	t.Helper()
	ref, ok := errors.AsType[*RetireRefusalError](err)
	if !ok {
		t.Fatalf("RetireKey = %v; want a *RetireRefusalError", err)
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("Err = %v, want %v", ref.Err, sentinel)
	}
	if got := ref.Code(); got != code {
		t.Errorf("Code() = %q, want %q", got, code)
	}
	if ref.Current != live.Current || ref.Previous != live.Previous {
		t.Errorf("refusal ids = %s, %s; want %s, %s", ref.Current, ref.Previous, live.Current, live.Previous)
	}
	return ref
}

// TestRetireKeyRefusesBeforeWrite checks each refusal of conditions 2 to 6
// of docs/rotation.md's "Retiring the previous key": its sentinel, wire
// code and facts, with the key file, the record and the rotation directory
// byte-unchanged, since every refusal runs before the first write.
func TestRetireKeyRefusesBeforeWrite(t *testing.T) {
	const day = 24 * time.Hour
	type refusal struct {
		sentinel  error
		code      string
		copy      string
		pending   []HolderCount
		notBefore time.Duration // past the recorded rotation time
	}
	cases := map[string]struct {
		prepare func(t *testing.T) (in RetireInput, live KeyIDs)
		want    refusal
	}{
		"no rotation": {func(t *testing.T) (RetireInput, KeyIDs) {
			f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
			return RetireInput{KeyFile: f, Pending: map[string]PendingCount{"a": zeroCount}}, f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrNoRotation, code: "key_no_rotation"}},
		"previous key gone before the re-seal": {func(t *testing.T) (RetireInput, KeyIDs) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
				t.Fatalf("rotation: exit %d, stderr %q; want 5", code, errOut)
			}
			if err := f.retire(t.Context()); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return RetireInput{KeyFile: f, Pending: map[string]PendingCount{"a": zeroCount}}, f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrNoRotation, code: "key_no_rotation"}},
		"rotation stopped before its re-seal": {func(t *testing.T) (RetireInput, KeyIDs) {
			path := filepath.Join(privateDir(t), "sealing.key")
			f := createKeyFile(t, path)
			if code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": failing()}); code != 5 {
				t.Fatalf("rotation: exit %d, stderr %q; want 5", code, errOut)
			}
			f = reopen(t, f, path)
			pastWait()
			return RetireInput{KeyFile: f, Pending: map[string]PendingCount{"a": zeroCount}}, f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrRotationIncomplete, code: "key_rotation_incomplete"}},
		"rotated with no record": {func(t *testing.T) (RetireInput, KeyIDs) {
			f := createKeyFile(t, filepath.Join(privateDir(t), "sealing.key"))
			if err := f.rotate(t.Context()); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return RetireInput{KeyFile: f, Pending: map[string]PendingCount{"a": zeroCount}}, f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrRotationIncomplete, code: "key_rotation_incomplete"}},
		"record not readable": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			if err := os.WriteFile(fx.rotationPath(recordName), []byte("sealed rotation 9\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrRotationIncomplete, code: "key_rotation_incomplete"}},
		"after copy missing": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			if err := os.Remove(fx.rotationPath(afterPrefix + fx.n)); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrCopyMismatch, code: "key_copy_mismatch", copy: "after"}},
		"after copy of another key file": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			if err := os.WriteFile(fx.rotationPath(afterPrefix+fx.n), []byte(otherKeyFile(t)), 0o600); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrCopyMismatch, code: "key_copy_mismatch", copy: "after"}},
		"longest ttl not passed": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedWithTTL(t, day, day, "a")
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrRetireWait, code: "key_retire_wait", notBefore: day}},
		"record with no ttl line": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			text := recordText("sealed rotation 1", "old "+fx.c, "new "+fx.n, "rotated "+strconv.FormatInt(fx.rotated, 10), "state resealed", "hook a")
			if err := os.WriteFile(fx.rotationPath(recordName), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrRotationIncomplete, code: "key_rotation_incomplete"}},
		"before copy missing": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			if err := os.Remove(fx.rotationPath(beforePrefix + fx.c)); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrCopyMismatch, code: "key_copy_mismatch", copy: "before"}},
		"before copy of another key file": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a")
			if err := os.WriteFile(fx.rotationPath(beforePrefix+fx.c), []byte(otherKeyFile(t)), 0o600); err != nil {
				t.Fatal(err)
			}
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrCopyMismatch, code: "key_copy_mismatch", copy: "before"}},
		"a holder counts a value": {func(t *testing.T) (RetireInput, KeyIDs) {
			fx := rotatedForRetire(t, "a", "b")
			fx.holders["b"].values["settings/restored"] = fx.old
			pastWait()
			return fx.input(), fx.f.Sealer().KeyIDs()
		}, refusal{sentinel: ErrValuesPending, code: "key_values_pending", pending: []HolderCount{{"b", 1}}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, live := tc.prepare(t)
				path := in.KeyFile.path
				before := treeState(t, path)
				var rotated int64
				if m := rotatedTimes.FindStringSubmatch(readRecordIfAny(t, path)); m != nil {
					rotated, _ = strconv.ParseInt(m[1], 10, 64)
				}
				_, err := RetireKey(t.Context(), in)
				ref := checkRetireRefusal(t, err, tc.want.sentinel, tc.want.code, live)
				if ref.Copy != tc.want.copy {
					t.Errorf("Copy = %q, want %q", ref.Copy, tc.want.copy)
				}
				if !slices.Equal(ref.Pending, tc.want.pending) {
					t.Errorf("Pending = %v, want %v", ref.Pending, tc.want.pending)
				}
				var notBefore time.Time
				if tc.want.notBefore != 0 {
					notBefore = time.Unix(rotated, 0).Add(tc.want.notBefore)
				}
				if !ref.NotBefore.Equal(notBefore) {
					t.Errorf("NotBefore = %v, want %v", ref.NotBefore, notBefore)
				}
				checkTreeUnchanged(t, path, before)
				if got := in.KeyFile.Sealer().KeyIDs(); got != live {
					t.Errorf("Sealer ids = %+v, want %+v", got, live)
				}
			})
		})
	}
}

// TestRetireKeyCopyFixes checks each copy's key_copy_mismatch, writing
// nothing, against its fix in docs/rotation.md: a missing or mismatched
// after-N refuses with Copy "after" and retires once rotate-key, run with the
// app stopped and the bad copy moved aside, takes it again; a missing or
// mismatched before-C refuses with Copy "before", which rotate-key cannot
// fix, and retires once the protected backup is put back; a mismatched
// retired-N refuses with Copy "retired" and retires once moved aside.
func TestRetireKeyCopyFixes(t *testing.T) {
	remove := func(t *testing.T, path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(t *testing.T, path string) {
		if err := os.WriteFile(path, []byte(otherKeyFile(t)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// rerunRotate is the after copy's fix: move a present copy aside, then
	// run rotate-key with the app stopped.
	rerunRotate := func(t *testing.T, fx *retireFixture, name, _ string) {
		if err := os.Rename(fx.rotationPath(name), fx.rotationPath(name+".aside")); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		fx.f = reopen(t, fx.f, fx.path)
		if code, _, errOut := runRotate(t, fx.f, map[string]ResealHook{"a": fx.holders["a"].hook()}); code != 0 {
			t.Fatalf("rotate-key: exit %d, stderr %q; want 0", code, errOut)
		}
	}
	// restoreBackup is the before copy's fix, once rotate-key is seen not to
	// be one.
	restoreBackup := func(t *testing.T, fx *retireFixture, name, backup string) {
		fx.f = reopen(t, fx.f, fx.path)
		code, _, errOut := runRotate(t, fx.f, map[string]ResealHook{"a": fx.holders["a"].hook()})
		if code != 5 || !strings.HasPrefix(errOut, "rotate-key: ErrCopyMismatch\n") {
			t.Errorf("rotate-key: exit %d, stderr %q; want 5, ErrCopyMismatch", code, errOut)
		}
		placeCopy(t, fx.path, name, backup)
	}
	moveAside := func(t *testing.T, fx *retireFixture, name, _ string) {
		if err := os.Rename(fx.rotationPath(name), fx.rotationPath(name+".aside")); err != nil {
			t.Fatal(err)
		}
	}
	after := func(fx *retireFixture) string { return afterPrefix + fx.n }
	before := func(fx *retireFixture) string { return beforePrefix + fx.c }
	retired := func(fx *retireFixture) string { return retiredPrefix + fx.n }
	cases := map[string]struct {
		name   func(fx *retireFixture) string
		damage func(t *testing.T, path string)
		fix    func(t *testing.T, fx *retireFixture, name, backup string)
		copy   string
	}{
		"after missing":      {after, remove, rerunRotate, "after"},
		"after mismatched":   {after, replace, rerunRotate, "after"},
		"before missing":     {before, remove, restoreBackup, "before"},
		"before mismatched":  {before, replace, restoreBackup, "before"},
		"retired mismatched": {retired, replace, moveAside, "retired"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a")
				pastWait()
				copyName := tc.name(fx)
				backup, err := os.ReadFile(fx.rotationPath(copyName))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				tc.damage(t, fx.rotationPath(copyName))
				state := treeState(t, fx.path)
				_, err = RetireKey(t.Context(), fx.input())
				if ref := checkRetireRefusal(t, err, ErrCopyMismatch, "key_copy_mismatch", KeyIDs{Current: fx.n, Previous: fx.c}); ref.Copy != tc.copy {
					t.Errorf("Copy = %q, want %q", ref.Copy, tc.copy)
				}
				checkTreeUnchanged(t, fx.path, state)
				tc.fix(t, fx, copyName, string(backup))
				fx.f = reopen(t, fx.f, fx.path)
				rep, err := RetireKey(t.Context(), fx.input())
				if want := (RetireReport{Retired: fx.c, Current: fx.n, Copy: retiredPrefix + fx.n}); err != nil || rep != want {
					t.Fatalf("RetireKey after the fix = %+v, %v; want %+v", rep, err, want)
				}
				checkRetired(t, fx)
			})
		})
	}
}

func zeroCount(context.Context, ResealInput) (int, error) { return 0, nil }

// readRecordIfAny returns the rotation record of the key file at path, or
// "" where none is.
func readRecordIfAny(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path + rotationSuffix + "/" + recordName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// TestRetireKeyMisuse checks that each wiring fault answers ErrMisuse and
// a keyless KeyFile ErrNoKey, writing nothing.
func TestRetireKeyMisuse(t *testing.T) {
	over := map[string]PendingCount{}
	for i := range maxHooks + 1 {
		over["h"+strconv.Itoa(i)] = zeroCount
	}
	cases := map[string]func(fx *retireFixture) RetireInput{
		"nil KeyFile": func(*retireFixture) RetireInput {
			return RetireInput{Pending: map[string]PendingCount{"a": zeroCount}}
		},
		"nil Pending": func(fx *retireFixture) RetireInput { return RetireInput{KeyFile: fx.f} },
		"empty Pending": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{}}
		},
		"over 4096 names": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: over}
		},
		"nil function": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"a": nil}}
		},
		"empty name": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"a": zeroCount, "": zeroCount}}
		},
		"258-byte name": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"a": zeroCount, strings.Repeat("a", 258): zeroCount}}
		},
		"a byte outside the alphabet": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"A": zeroCount}}
		},
		"a negative count": func(fx *retireFixture) RetireInput {
			return RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"a": func(context.Context, ResealInput) (int, error) { return -1, nil }}}
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a")
				pastWait()
				before := treeState(t, fx.path)
				_, err := RetireKey(t.Context(), input(fx))
				if !errors.Is(err, ErrMisuse) {
					t.Errorf("RetireKey = %v, want ErrMisuse", err)
				}
				if _, ok := errors.AsType[*RetireRefusalError](err); ok {
					t.Errorf("RetireKey = %v, a refusal; want a wiring fault", err)
				}
				checkTreeUnchanged(t, fx.path, before)
			})
		})
	}
	t.Run("keyless KeyFile", func(t *testing.T) {
		dir := privateDir(t)
		f := openKeyless(t, filepath.Join(dir, "sealing.key"))
		_, err := RetireKey(t.Context(), RetireInput{KeyFile: f, Pending: map[string]PendingCount{"a": zeroCount}})
		if !errors.Is(err, ErrNoKey) {
			t.Errorf("RetireKey = %v, want ErrNoKey", err)
		}
		checkEmptyDir(t, dir)
	})
	t.Run("zero KeyFile", func(t *testing.T) {
		_, err := RetireKey(t.Context(), RetireInput{KeyFile: &KeyFile{}, Pending: map[string]PendingCount{"a": zeroCount}})
		if !errors.Is(err, ErrNoKey) {
			t.Errorf("RetireKey = %v, want ErrNoKey", err)
		}
	})
}

// TestRetireKeyWaitsLongestTTL checks the wait: until the recorded
// rotation time plus the larger of the bound the rotation recorded and the
// live key file's, so a bound that shrank after the rotation cannot
// shorten it. One nanosecond before, it refuses with that time as
// NotBefore; at it, it retires.
func TestRetireKeyWaitsLongestTTL(t *testing.T) {
	cases := map[string]struct {
		offline, live, wait time.Duration
	}{
		"recorded 24 hours, live 1 hour":  {24 * time.Hour, time.Hour, 24 * time.Hour},
		"recorded 1 hour, live 24 hours":  {time.Hour, 24 * time.Hour, 24 * time.Hour},
		"both 1 hour":                     {time.Hour, time.Hour, time.Hour},
		"recorded none, live 1 hour":      {0, time.Hour, time.Hour},
		"recorded 1.5 seconds, live none": {1500 * time.Millisecond, 0, 2 * time.Second},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedWithTTL(t, c.offline, c.live, "a")
				notBefore := time.Unix(fx.rotated, 0).Add(c.wait)
				time.Sleep(time.Until(notBefore) - time.Nanosecond)
				_, err := RetireKey(t.Context(), fx.input())
				ref := checkRetireRefusal(t, err, ErrRetireWait, "key_retire_wait", KeyIDs{Current: fx.n, Previous: fx.c})
				if !ref.NotBefore.Equal(notBefore) {
					t.Errorf("NotBefore = %v, want %v", ref.NotBefore, notBefore)
				}
				time.Sleep(time.Nanosecond)
				rep, err := RetireKey(t.Context(), fx.input())
				if err != nil || rep.Retired != fx.c {
					t.Errorf("at the wait's end RetireKey = %+v, %v; want %s retired", rep, err, fx.c)
				}
			})
		})
	}
	t.Run("none declared", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := rotatedForRetire(t, "a")
			time.Sleep(time.Until(time.Unix(fx.rotated, 0)))
			rep, err := RetireKey(t.Context(), fx.input())
			if err != nil || rep.Retired != fx.c {
				t.Errorf("at the rotation time RetireKey = %+v, %v; want %s retired", rep, err, fx.c)
			}
		})
	})
}

// TestRetireKeySumsCounts checks the counts: each runs in name order with
// the live Sealer and the before copy's as Before; of three holders, one
// counting 2 refuses naming that holder alone; a count's error ends the
// call with that error, running no later count, and no write; all zero
// retires.
func TestRetireKeySumsCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := rotatedForRetire(t, "a", "b", "c")
		pastWait()
		var calls []string
		answers := map[string]int{"a": 0, "b": 2, "c": 0}
		var fail error
		counts := map[string]PendingCount{}
		for name := range answers {
			counts[name] = func(_ context.Context, in ResealInput) (int, error) {
				calls = append(calls, name)
				if got := in.Sealer.KeyIDs(); got != (KeyIDs{Current: fx.n, Previous: fx.c}) {
					t.Errorf("%s: in.Sealer ids = %+v, want the live key file's", name, got)
				}
				if got := in.Before.KeyIDs(); got != (KeyIDs{Current: fx.c}) {
					t.Errorf("%s: in.Before ids = %+v, want the before copy's", name, got)
				}
				if name == "b" && fail != nil {
					return 0, fail
				}
				return answers[name], nil
			}
		}
		in := RetireInput{KeyFile: fx.f, Pending: counts}
		before := treeState(t, fx.path)
		_, err := RetireKey(t.Context(), in)
		ref := checkRetireRefusal(t, err, ErrValuesPending, "key_values_pending", KeyIDs{Current: fx.n, Previous: fx.c})
		if want := []HolderCount{{"b", 2}}; !slices.Equal(ref.Pending, want) {
			t.Errorf("Pending = %v, want %v", ref.Pending, want)
		}
		if want := []string{"a", "b", "c"}; !slices.Equal(calls, want) {
			t.Errorf("counts ran %v, want %v", calls, want)
		}
		checkTreeUnchanged(t, fx.path, before)

		fail = errors.New("marker-3b0e")
		if _, err := RetireKey(t.Context(), in); !errors.Is(err, fail) {
			t.Errorf("RetireKey = %v, want the count's error", err)
		}
		checkTreeUnchanged(t, fx.path, before)

		answers["b"], fail = 0, nil
		if rep, err := RetireKey(t.Context(), in); err != nil || rep.Retired != fx.c {
			t.Errorf("RetireKey = %+v, %v; want %s retired", rep, err, fx.c)
		}
		if want := []string{"a", "b", "c", "a", "b", "a", "b", "c"}; !slices.Equal(calls, want) {
			t.Errorf("counts over the three calls ran %v, want %v", calls, want)
		}

		var names []string
		for i := range 16 {
			names = append(names, "h"+strconv.Itoa(100+i))
		}
		many := rotatedForRetire(t, names...)
		pastWait()
		calls = nil
		ordered := map[string]PendingCount{}
		for _, name := range names {
			ordered[name] = func(context.Context, ResealInput) (int, error) { calls = append(calls, name); return 0, nil }
		}
		if _, err := RetireKey(t.Context(), RetireInput{KeyFile: many.f, Pending: ordered}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(calls, names) {
			t.Errorf("16 counts ran %v, want name order", calls)
		}
	})
}

// TestRetireKeyHolderNamesMatch checks that a holder keeps one name in the
// hooks and counts maps: a counts map lacking a hook the record lists, or
// naming a holder the record does not list, refuses ErrValuesPending naming
// that holder (-1 for a hook with no count, 0 for a count with no hook)
// before any count runs, writing nothing.
func TestRetireKeyHolderNamesMatch(t *testing.T) {
	cases := map[string]struct {
		names []string
		want  []HolderCount
	}{
		"a hook with no count":  {[]string{"a"}, []HolderCount{{"b", -1}}},
		"a count with no hook":  {[]string{"a", "b", "x"}, []HolderCount{{"x", 0}}},
		"one of each":           {[]string{"a", "x"}, []HolderCount{{"b", -1}, {"x", 0}}},
		"another name for both": {[]string{"0"}, []HolderCount{{"0", 0}, {"a", -1}, {"b", -1}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a", "b")
				pastWait()
				ran := 0
				counts := map[string]PendingCount{}
				for _, n := range tc.names {
					counts[n] = func(context.Context, ResealInput) (int, error) { ran++; return 0, nil }
				}
				before := treeState(t, fx.path)
				_, err := RetireKey(t.Context(), RetireInput{KeyFile: fx.f, Pending: counts})
				ref := checkRetireRefusal(t, err, ErrValuesPending, "key_values_pending", KeyIDs{Current: fx.n, Previous: fx.c})
				if !slices.Equal(ref.Pending, tc.want) {
					t.Errorf("Pending = %v, want %v", ref.Pending, tc.want)
				}
				if ran != 0 {
					t.Errorf("%d counts ran, want none", ran)
				}
				checkTreeUnchanged(t, fx.path, before)
			})
		})
	}
}

// TestRetireKeyInPlace checks a retire: a Sealer taken before the call
// opens a value under the previous key before it and not after; its
// previous key ID is then empty; retired-N holds N alone and the key
// file's bytes; the record reads done; the earlier copies stay.
func TestRetireKeyInPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := rotatedForRetire(t, "a")
		pastWait()
		s := fx.f.Sealer()
		if p, cur, err := s.OpenAtRest(holderPurpose, fx.old); err != nil || cur || string(p) != "old" {
			t.Fatalf("before the retire the old value opens %q, %v, %v; want old, not current", p, cur, err)
		}
		rep, err := RetireKey(t.Context(), fx.input())
		if want := (RetireReport{Retired: fx.c, Current: fx.n, Copy: "retired-" + fx.n}); err != nil || rep != want {
			t.Fatalf("RetireKey = %+v, %v; want %+v", rep, err, want)
		}
		if _, _, err := s.OpenAtRest(holderPurpose, fx.old); !errors.Is(err, ErrInvalid) {
			t.Errorf("after the retire the old value opens with %v, want ErrInvalid", err)
		}
		if got := s.KeyIDs(); got != (KeyIDs{Current: fx.n}) {
			t.Errorf("KeyIDs = %+v, want %s alone", got, fx.n)
		}
		if got := fileIDs(t, fx.path); got != (KeyIDs{Current: fx.n}) {
			t.Errorf("key file ids = %+v, want %s alone", got, fx.n)
		}
		if got := fileIDs(t, fx.rotationPath(rep.Copy)); got != (KeyIDs{Current: fx.n}) {
			t.Errorf("%s ids = %+v, want %s alone", rep.Copy, got, fx.n)
		}
		if got, want := readFile(t, fx.rotationPath(rep.Copy)), readFile(t, fx.path); got != want {
			t.Errorf("%s = %q, want the key file %q", rep.Copy, got, want)
		}
		want := recordText("sealed rotation 1", "old "+fx.c, "new "+fx.n, "rotated "+strconv.FormatInt(fx.rotated, 10), "ttl 0", "state done", "hook a")
		if got := readFile(t, fx.rotationPath(recordName)); got != want {
			t.Errorf("record = %q, want %q", got, want)
		}
		for _, name := range []string{beforePrefix + fx.c, afterPrefix + fx.n} {
			if _, err := os.Lstat(fx.rotationPath(name)); err != nil {
				t.Errorf("%s: %v; want it kept", name, err)
			}
		}
	})
}

// TestRetireKeyFinishesCopy checks each stop after the retire's write
// resumed to done: with retired-N missing, rotate-key refuses
// ErrRetireUnfinished and the next RetireKey takes it, answering Retired
// empty; a write the KeyFile could not install is finished with after-N
// gone, since no condition is checked again; a retired-N published and
// unchecked is checked, ending done holding N alone, and one holding both
// keys refuses ErrCopyMismatch with Copy "retired", writing nothing, until
// it is moved aside.
func TestRetireKeyFinishesCopy(t *testing.T) {
	landed := map[string]func(n string, d []byte) bool{
		"stop at retired-N":                func(n string, _ []byte) bool { return strings.HasPrefix(n, retiredPrefix) },
		"stop before the record's retired": func(n string, d []byte) bool { return isRecord(n, d, "state retired") },
	}
	for name, match := range landed {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a")
				pastWait()
				fired := stopOnce(t, stopRefused, nil, match)
				if _, err := RetireKey(t.Context(), fx.input()); err == nil || !*fired {
					t.Fatalf("stopped call = %v, fired %v; want an error", err, *fired)
				}
				if got := fileIDs(t, fx.path); got != (KeyIDs{Current: fx.n}) {
					t.Fatalf("key file ids = %+v, want the retire landed", got)
				}
				f := reopen(t, fx.f, fx.path)
				code, _, errOut := runRotate(t, f, map[string]ResealHook{"a": fx.holders["a"].hook()})
				if code != 1 || !strings.HasPrefix(errOut, "rotate-key: ErrRetireUnfinished\n") {
					t.Errorf("rotate-key: exit %d, stderr %q; want 1, ErrRetireUnfinished", code, errOut)
				}
				f = reopen(t, f, fx.path)
				rep, err := RetireKey(t.Context(), RetireInput{KeyFile: f, Pending: fx.counts()})
				if want := (RetireReport{Current: fx.n, Copy: "retired-" + fx.n}); err != nil || rep != want {
					t.Fatalf("next RetireKey = %+v, %v; want %+v", rep, err, want)
				}
				checkRetired(t, fx)
			})
		})
	}
	t.Run("stop before the record's done", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := rotatedForRetire(t, "a")
			pastWait()
			stopOnce(t, stopRefused, nil, func(n string, d []byte) bool { return isRecord(n, d, "state done") })
			if _, err := RetireKey(t.Context(), fx.input()); err == nil {
				t.Fatal("stopped call = nil, want an error")
			}
			rep, err := RetireKey(t.Context(), fx.input())
			if want := (RetireReport{Current: fx.n, Copy: "retired-" + fx.n}); err != nil || rep != want {
				t.Fatalf("next RetireKey = %+v, %v; want %+v", rep, err, want)
			}
			checkRetired(t, fx)
		})
	})
	for name, kind := range map[string]stopKind{"retire not durable": stopNotDurable, "retire renamed, not reported": stopRenameTook} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a")
				pastWait()
				stopOnce(t, kind, nil, func(n string, _ []byte) bool { return n == filepath.Base(fx.path) })
				if _, err := RetireKey(t.Context(), fx.input()); err == nil {
					t.Fatal("stopped call = nil, want an error")
				}
				if got := fx.f.Sealer().KeyIDs(); got != (KeyIDs{Current: fx.n, Previous: fx.c}) {
					t.Errorf("Sealer ids after the stop = %+v, want both keys", got)
				}
				if got := fileIDs(t, fx.path); got != (KeyIDs{Current: fx.n}) {
					t.Fatalf("key file ids after the stop = %+v, want the retire's write landed", got)
				}
				after := fx.rotationPath(afterPrefix + fx.n)
				if err := os.Rename(after, after+".aside"); err != nil {
					t.Fatal(err)
				}
				rep, err := RetireKey(t.Context(), fx.input())
				if want := (RetireReport{Retired: fx.c, Current: fx.n, Copy: "retired-" + fx.n}); err != nil || rep != want {
					t.Fatalf("next RetireKey = %+v, %v; want %+v", rep, err, want)
				}
				if got := fx.f.Sealer().KeyIDs(); got != (KeyIDs{Current: fx.n}) {
					t.Errorf("Sealer ids = %+v, want %s alone", got, fx.n)
				}
				checkRetired(t, fx)
			})
		})
	}
	isRetiredN := func(n string, _ []byte) bool { return strings.HasPrefix(n, retiredPrefix) }
	for name, kind := range map[string]stopKind{"retired-N not durable": stopNotDurable, "retired-N renamed, not reported": stopRenameTook} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := rotatedForRetire(t, "a")
				pastWait()
				stopOnce(t, kind, nil, isRetiredN)
				if _, err := RetireKey(t.Context(), fx.input()); err == nil {
					t.Fatal("stopped call = nil, want an error")
				}
				if _, err := os.Lstat(fx.rotationPath(retiredPrefix + fx.n)); err != nil {
					t.Fatalf("retired-N after the stop: %v; want it published", err)
				}
				if rec := readFile(t, fx.rotationPath(recordName)); !strings.Contains(rec, "state retired\n") {
					t.Fatalf("record after the stop = %q, want state retired", rec)
				}
				rep, err := RetireKey(t.Context(), fx.input())
				if want := (RetireReport{Current: fx.n, Copy: "retired-" + fx.n}); err != nil || rep != want {
					t.Fatalf("next RetireKey = %+v, %v; want %+v", rep, err, want)
				}
				checkRetired(t, fx)
			})
		})
	}
	t.Run("retired-N published, holding both keys", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := rotatedForRetire(t, "a")
			pastWait()
			stopOnce(t, stopNotDurable, nil, isRetiredN)
			if _, err := RetireKey(t.Context(), fx.input()); err == nil {
				t.Fatal("stopped call = nil, want an error")
			}
			placeCopy(t, fx.path, retiredPrefix+fx.n, readFile(t, fx.rotationPath(afterPrefix+fx.n)))
			before := treeState(t, fx.path)
			_, err := RetireKey(t.Context(), fx.input())
			if ref := checkRetireRefusal(t, err, ErrCopyMismatch, "key_copy_mismatch", KeyIDs{Current: fx.n}); ref.Copy != "retired" {
				t.Errorf("Copy = %q, want retired", ref.Copy)
			}
			checkTreeUnchanged(t, fx.path, before)
			if err := os.Rename(fx.rotationPath(retiredPrefix+fx.n), fx.rotationPath(retiredPrefix+fx.n+".aside")); err != nil {
				t.Fatal(err)
			}
			rep, err := RetireKey(t.Context(), fx.input())
			if want := (RetireReport{Current: fx.n, Copy: retiredPrefix + fx.n}); err != nil || rep != want {
				t.Fatalf("RetireKey after the fix = %+v, %v; want %+v", rep, err, want)
			}
			checkRetired(t, fx)
		})
	})
}

// checkRetired checks the state a finished retire of fx leaves: the key
// file and retired-N hold N alone, and the record reads done.
func checkRetired(t *testing.T, fx *retireFixture) {
	t.Helper()
	if got := fileIDs(t, fx.path); got != (KeyIDs{Current: fx.n}) {
		t.Errorf("key file ids = %+v, want %s alone", got, fx.n)
	}
	if got := fileIDs(t, fx.rotationPath(retiredPrefix+fx.n)); got != (KeyIDs{Current: fx.n}) {
		t.Errorf("retired-N ids = %+v, want %s alone", got, fx.n)
	}
	want := recordText("sealed rotation 1", "old "+fx.c, "new "+fx.n, "rotated "+strconv.FormatInt(fx.rotated, 10), "ttl 0", "state done", "hook a")
	if got := readFile(t, fx.rotationPath(recordName)); got != want {
		t.Errorf("record = %q, want %q", got, want)
	}
}

// TestRetireKeyIdempotent checks that a call after a retire, on the same
// KeyFile and after a restart, answers nil with Retired empty and writes
// nothing.
func TestRetireKeyIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := rotatedForRetire(t, "a")
		pastWait()
		if _, err := RetireKey(t.Context(), fx.input()); err != nil {
			t.Fatal(err)
		}
		before := treeState(t, fx.path)
		want := RetireReport{Current: fx.n, Copy: "retired-" + fx.n}
		if rep, err := RetireKey(t.Context(), fx.input()); err != nil || rep != want {
			t.Errorf("second call = %+v, %v; want %+v", rep, err, want)
		}
		checkTreeUnchanged(t, fx.path, before)
		f := reopen(t, fx.f, fx.path)
		before = treeState(t, fx.path)
		if rep, err := RetireKey(t.Context(), RetireInput{KeyFile: f, Pending: fx.counts()}); err != nil || rep != want {
			t.Errorf("call after a restart = %+v, %v; want %+v", rep, err, want)
		}
		checkTreeUnchanged(t, fx.path, before)
	})
}

// TestRetireKeyOneAtATime checks that two concurrent calls on one KeyFile
// retire once: both answer nil, one with the old key retired, and no two
// counts run at once. Each count is slow work, a real sleep, and so is the
// wait: synctest cannot advance its clock past a goroutine blocked on a
// mutex.
func TestRetireKeyOneAtATime(t *testing.T) {
	fx := rotatedForRetire(t, "a")
	time.Sleep(time.Until(time.Unix(fx.rotated, 0).Add(time.Second)))
	var inFlight, overlaps atomic.Int32
	count := func(context.Context, ResealInput) (int, error) {
		if inFlight.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(50 * time.Millisecond)
		inFlight.Add(-1)
		return 0, nil
	}
	in := RetireInput{KeyFile: fx.f, Pending: map[string]PendingCount{"a": count}}
	start := make(chan struct{})
	reports := make([]RetireReport, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			reports[i], errs[i] = RetireKey(t.Context(), in)
		})
	}
	close(start)
	wg.Wait()
	retired := 0
	for i := range 2 {
		if errs[i] != nil {
			t.Errorf("call %d = %v, want nil", i, errs[i])
		}
		if reports[i].Retired == fx.c {
			retired++
		}
	}
	if retired != 1 {
		t.Errorf("%d calls retired %s, want one: %+v", retired, fx.c, reports)
	}
	if n := overlaps.Load(); n != 0 {
		t.Errorf("%d counts ran while another ran, want none", n)
	}
	checkRetired(t, fx)
}

// TestRetireKeyDerivedPending checks a derived holder's count, judged with
// the before copy as Before: after a completed rotation its store is given
// back a value under the old key's derivation and one under neither; it
// counts 1 and RetireKey refuses naming it; with before-C moved aside it
// refuses ErrCopyMismatch before any count runs; with the old derived
// value sealed again it retires.
func TestRetireKeyDerivedPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const holder = "accounts.totp"
		path := filepath.Join(privateDir(t), "sealing.key")
		f := createKeyFile(t, path)
		c := fileIDs(t, path).Current
		sub, err := derivedBytes(f.Sealer(), holderLabel)
		if err != nil {
			t.Fatal(err)
		}
		v0, err := New(sub).SealAtRest(holderPurpose, []byte("totp"))
		if err != nil {
			t.Fatal(err)
		}
		h := &derivedHolder{values: map[string]string{"user/1": v0}}
		if code, _, errOut := runRotate(t, f, map[string]ResealHook{holder: h.hook()}); code != 0 {
			t.Fatalf("rotation: exit %d, stderr %q; want 0", code, errOut)
		}
		f = reopen(t, f, path)
		n := fileIDs(t, path).Current
		var neither [32]byte
		neither[0] = 1
		vn, err := New(neither).SealAtRest(holderPurpose, []byte("lost"))
		if err != nil {
			t.Fatal(err)
		}
		h.values["user/2"], h.values["user/3"] = v0, vn
		ran := 0
		count := func(ctx context.Context, in ResealInput) (int, error) {
			ran++
			p, err := h.hook().Pending(ctx, in)
			return p.Stale, err
		}
		in := RetireInput{KeyFile: f, Pending: map[string]PendingCount{holder: count}}
		pastWait()
		live := KeyIDs{Current: n, Previous: c}

		before := treeState(t, path)
		_, err = RetireKey(t.Context(), in)
		ref := checkRetireRefusal(t, err, ErrValuesPending, "key_values_pending", live)
		if want := []HolderCount{{holder, 1}}; !slices.Equal(ref.Pending, want) {
			t.Errorf("Pending = %v, want %v", ref.Pending, want)
		}
		checkTreeUnchanged(t, path, before)

		copyPath := filepath.Join(path+rotationSuffix, beforePrefix+c)
		if err := os.Rename(copyPath, copyPath+".aside"); err != nil {
			t.Fatal(err)
		}
		before, ran = treeState(t, path), 0
		_, err = RetireKey(t.Context(), in)
		if ref := checkRetireRefusal(t, err, ErrCopyMismatch, "key_copy_mismatch", live); ref.Copy != "before" {
			t.Errorf("Copy = %q, want before", ref.Copy)
		}
		if ran != 0 {
			t.Errorf("%d counts ran with before-C missing, want none", ran)
		}
		checkTreeUnchanged(t, path, before)
		if err := os.Rename(copyPath+".aside", copyPath); err != nil {
			t.Fatal(err)
		}

		newSub, err := derivedBytes(f.Sealer(), holderLabel)
		if err != nil {
			t.Fatal(err)
		}
		if h.values["user/2"], err = New(newSub).SealAtRest(holderPurpose, []byte("totp")); err != nil {
			t.Fatal(err)
		}
		if rep, err := RetireKey(t.Context(), in); err != nil || rep.Retired != c {
			t.Errorf("RetireKey = %+v, %v; want %s retired", rep, err, c)
		}
	})
}

// TestRetireNeedsNoRestart pins the fact the no-restart condition rests on:
// after RunRotateKey, a Sealer from Derive holds the new key's derivation,
// as format.md computes it, and one held across RetireKey keeps it and
// still opens what it sealed.
func TestRetireNeedsNoRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := rotatedForRetire(t, "a")
		pastWait()
		keys := keysOf(readFile(t, fx.path))
		newKey, err := hex.DecodeString(keys[0])
		if err != nil {
			t.Fatal(err)
		}
		labels := []Label{"example/totp", "example/device", "example/csrf"}
		held := map[Label]*Sealer{}
		sealedBefore := map[Label]string{}
		for _, l := range labels {
			held[l] = fx.f.Sealer().Derive(l)
			v, err := held[l].SealAtRest(holderPurpose, []byte(l))
			if err != nil {
				t.Fatal(err)
			}
			sealedBefore[l] = v
		}
		check := func(when string) {
			for _, l := range labels {
				key := held[l].load()
				want := refHKDF(newKey, nil, "sealed/subkey\x00"+string(l), keyLen)
				if key == nil || string(key.keys[0].bytes()) != string(want) {
					t.Errorf("%s: held Derive(%s) holds no key or another; want the new key's %x", when, l, want)
				}
				if p, current, err := held[l].OpenAtRest(holderPurpose, sealedBefore[l]); err != nil || !current || string(p) != string(l) {
					t.Errorf("%s: held Derive(%s).OpenAtRest = %q, %v, %v; want %s, current", when, l, p, current, err, l)
				}
			}
		}
		check("after the start")
		if _, err := RetireKey(t.Context(), fx.input()); err != nil {
			t.Fatal(err)
		}
		check("after RetireKey")
	})
}

// TestRetireKeyRefusalTable checks docs/rotation.md's retire table against
// every wire code RetireRefusalError answers: one row per code, and for
// key_copy_mismatch one per copy, before, after and retired, naming the sentinel
// whose refusal answers it.
func TestRetireKeyRefusalTable(t *testing.T) {
	sentinels := map[string]error{
		"ErrNoRotation": ErrNoRotation, "ErrRotationIncomplete": ErrRotationIncomplete,
		"ErrCopyMismatch": ErrCopyMismatch, "ErrRetireWait": ErrRetireWait, "ErrValuesPending": ErrValuesPending,
	}
	type row struct{ code, copy string }
	doc := map[row]bool{}
	for _, cells := range docTable(t, "## Retiring the previous key") {
		r := row{code: cells[0], copy: cells[1]}
		if doc[r] {
			t.Errorf("docs/rotation.md lists %s, copy %q, twice", r.code, r.copy)
		}
		doc[r] = true
		err, ok := sentinels[cells[2]]
		if !ok {
			t.Errorf("docs/rotation.md row %s names %q, no refusal sentinel", r.code, cells[2])
			continue
		}
		if got := (&RetireRefusalError{Err: err, Copy: r.copy}).Code(); got != r.code {
			t.Errorf("docs/rotation.md gives %s the code %s; its refusal answers %q", cells[2], r.code, got)
		}
	}
	want := map[row]bool{}
	for _, c := range refusalCodes {
		if c.err == ErrCopyMismatch {
			want[row{c.code, "after"}], want[row{c.code, "before"}], want[row{c.code, "retired"}] = true, true, true
			continue
		}
		want[row{c.code, ""}] = true
	}
	if !maps.Equal(doc, want) {
		t.Errorf("docs/rotation.md rows = %v, want %v", doc, want)
	}
}
