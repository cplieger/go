package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// A WithDataMode write keeps the staged file's inherited entries, which only
// a key write drops, and reports what they grant.
func TestWithDataMode_ReportsTheAccessControlList(t *testing.T) {
	for name, tc := range map[string]struct {
		lists map[string][]byte
		want  *Reach
	}{
		"an inherited named user": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)},
			want:  &Reach{Kind: ReachFile, Principals: PrincipalNamedUser},
		},
		"the trivial list": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)},
		},
		"an undecodable list": {
			lists: map[string][]byte{xattrNFS4XDR: []byte("not an acl")},
			want:  &Reach{Kind: ReachUnproven},
		},
	} {
		for _, form := range writeForms() {
			t.Run(name+" "+form.name, func(t *testing.T) {
				sets, removed := fakeXattrs(t, serveMany(tc.lists))
				root, dir := openTestRoot(t)
				res, err := form.write(t.Context(), root, dir, "data", []byte("x"), WithDataMode(0o600))
				if err != nil {
					t.Fatalf("%s = %v, want nil", form.name, err)
				}
				assertReach(t, res.Reach, tc.want)
				if len(sets) != 0 || len(*removed) != 0 {
					t.Errorf("list writes = %v, removals = %v, want none", sets, *removed)
				}
				assertContent(t, filepath.Join(dir, "data"), "x")
			})
		}
	}
}

func TestWithDataMode_PublishesTheModeAndReportsItsReach(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want *Reach
	}{
		{"0600", 0o600, nil},
		{"0400", 0o400, nil},
		{"0644", 0o644, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits | PrincipalOtherBits}},
		{"0604", 0o604, &Reach{Kind: ReachFile, Principals: PrincipalOtherBits}},
	} {
		for _, form := range writeForms() {
			t.Run(tc.name+" "+form.name, func(t *testing.T) {
				withUmask(t, 0o077)
				withoutLists(t)
				root, dir := openTestRoot(t)
				res, err := form.write(t.Context(), root, dir, "data.json", []byte("{}"), WithDataMode(tc.mode))
				if err != nil {
					t.Fatalf("%s(WithDataMode(%#o)) = %v, want nil", form.name, tc.mode, err)
				}
				assertReach(t, res.Reach, tc.want)
				fi, err := os.Stat(filepath.Join(dir, "data.json"))
				if err != nil {
					t.Fatal(err)
				}
				if got := fi.Mode().Perm(); got != tc.mode {
					t.Errorf("published mode = %#o, want %#o", got, tc.mode)
				}
				assertContent(t, filepath.Join(dir, "data.json"), "{}")
			})
		}
	}
}

// Result.Reach is set under either mode option, as CheckDataFile reads the
// published file, and only WithMode warns about it. Serial: captureDefault.
func TestResultReach_IsSetUnderAModeOption(t *testing.T) {
	for name, tc := range map[string]struct {
		opts       []WriteOption
		set, warns bool
	}{
		"no mode option":             {},
		"WithMode(0o644)":            {opts: []WriteOption{WithMode(0o644)}, set: true, warns: true},
		"WithDataMode then WithMode": {opts: []WriteOption{WithDataMode(0o644), WithMode(0o644)}, set: true, warns: true},
		"WithMode then WithDataMode": {opts: []WriteOption{WithMode(0o644), WithDataMode(0o644)}, set: true},
	} {
		for _, form := range writeForms() {
			t.Run(name+" "+form.name, func(t *testing.T) {
				root, dir := openTestRoot(t)
				logged := captureDefault(t)
				res, err := form.write(t.Context(), root, dir, "f", []byte("x"), tc.opts...)
				if err != nil {
					t.Fatalf("%s = %v, want nil", form.name, err)
				}
				var want *Reach
				if tc.set {
					want = fileReach(t, filepath.Join(dir, "f"))
					if want == nil {
						t.Fatal("CheckDataFile(0644) = nil, want group or other reach")
					}
				}
				if !sameReach(res.Reach, want) {
					t.Errorf("Result.Reach = %v, want %v", res.Reach, want)
				}
				if !tc.warns {
					want = nil
				}
				// Off Linux the pending form's 0600 staging file is unproven too, so it
				// warns at its staging and again at commit.
				if want != nil && !readsLists && strings.HasPrefix(form.name, "PendingFile") {
					if n := logged.CountLevelExact(slog.LevelWarn, warnPrivateFile); n != 2 {
						t.Errorf("%d warnings, want 2: the staging reach, then the commit's", n)
					}
					return
				}
				assertWarnedReach(t, logged, warnPrivateFile, want)
			})
		}
	}
}

// fileReach is CheckDataFile's reach of the file at path.
func fileReach(t *testing.T, path string) *Reach {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reach, err := CheckDataFile(f)
	if err != nil {
		t.Fatalf("CheckDataFile = %v", err)
	}
	return reach
}

// unprovenAt is the reach a write reports for path when the filesystem did
// not store its mode: ReachUnproven over the classes the file shows.
func unprovenAt(t *testing.T, path string) *Reach {
	t.Helper()
	r := &Reach{Kind: ReachUnproven}
	if shown := fileReach(t, path); shown != nil {
		r.Principals = shown.Principals
	}
	return r
}

// The mode options replace each other: on a filesystem that stores no mode
// both publish with ReachUnproven, WithMode staging at 0600 and warning, and
// WithDataMode staging at its own mode, silent. Serial: captureDefault.
func TestWithDataMode_AndWithModeReplaceEachOther(t *testing.T) {
	for name, tc := range map[string]struct {
		opts  []WriteOption
		asked []os.FileMode
		warns bool
	}{
		"WithMode last":     {opts: []WriteOption{WithDataMode(0o644), WithMode(0o600)}, asked: []os.FileMode{0o600, 0o600}, warns: true},
		"WithDataMode last": {opts: []WriteOption{WithMode(0o600), WithDataMode(0o644)}, asked: []os.FileMode{0o644, 0o644}},
	} {
		t.Run(name, func(t *testing.T) {
			asked := stubEnforceMode(t)
			logged := captureDefault(t)
			path := filepath.Join(t.TempDir(), "f")
			res, err := WriteFile(t.Context(), path, []byte("x"), tc.opts...)
			if err != nil {
				t.Fatalf("WriteFile = %v, want nil", err)
			}
			want := unprovenAt(t, path)
			if !sameReach(res.Reach, want) {
				t.Errorf("Result.Reach = %v, want %v", res.Reach, want)
			}
			if got := asked(); !slices.Equal(got, tc.asked) {
				t.Errorf("asked enforceMode for %#o, want %#o", got, tc.asked)
			}
			if !tc.warns {
				want = nil
			}
			assertWarnedReach(t, logged, warnPrivateFile, want)
		})
	}
}

// A mode the filesystem did not store publishes the data and reports a reach
// the write cannot show.
func TestWithDataMode_PublishesAModeNotStoredAsUnproven(t *testing.T) {
	for _, form := range writeForms() {
		t.Run(form.name, func(t *testing.T) {
			stubEnforceMode(t)
			root, dir := openTestRoot(t)
			res, err := form.write(t.Context(), root, dir, "data", []byte("payload"), WithDataMode(0o600))
			if err != nil {
				t.Fatalf("%s = %v, want nil", form.name, err)
			}
			if res.Reach == nil || res.Reach.Kind != ReachUnproven {
				t.Errorf("Result.Reach = %v, want Kind ReachUnproven", res.Reach)
			}
			assertContent(t, filepath.Join(dir, "data"), "payload")
		})
	}
}

// failChmodAt makes the at-th enforceMode call fail as an fchmod refused with
// errno; every other call is the real one.
func failChmodAt(t *testing.T, at int, errno syscall.Errno) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	calls := 0
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		calls++
		if calls == at {
			return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: errno}
		}
		return orig(f, want, name)
	}
}

// EPERM on either chmod of the staged temp is a filesystem refusing the mode,
// so the data is published; the reach is unproven when the chmod before the
// rename was the one refused.
func TestWithDataMode_PublishesAChmodEPERM(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
		want   *Reach
	}{
		{"at create", 1, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits | PrincipalOtherBits}},
		{"before the rename", 2, &Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits | PrincipalOtherBits}},
	} {
		for _, form := range writeForms() {
			t.Run(tc.name+" "+form.name, func(t *testing.T) {
				withUmask(t, 0o022)
				failChmodAt(t, tc.failAt, syscall.EPERM)
				withoutLists(t)
				root, dir := openTestRoot(t)
				res, err := form.write(t.Context(), root, dir, "data", []byte("payload"), WithDataMode(0o644))
				if err != nil {
					t.Fatalf("%s = %v, want nil", form.name, err)
				}
				assertReach(t, res.Reach, tc.want)
				assertContent(t, filepath.Join(dir, "data"), "payload")
			})
		}
	}
}

// Any other chmod failure still fails the write, at whichever of the two
// chmods it happens, and leaves no temp and the old target.
func TestWithDataMode_FailsOnAChmodError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
		phase  WritePhase
	}{
		{"at create", 1, PhaseTempCreate},
		{"before the rename", 2, PhaseTempChmod},
	} {
		for _, form := range writeForms() {
			t.Run(tc.name+" "+form.name, func(t *testing.T) {
				failChmodAt(t, tc.failAt, syscall.EIO)
				root, dir := openTestRoot(t)
				target := filepath.Join(dir, "data")
				if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := form.write(t.Context(), root, dir, "data", []byte("new"), WithDataMode(0o644))
				if !errors.Is(err, syscall.EIO) {
					t.Fatalf("%s = %v, want EIO", form.name, err)
				}
				if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != tc.phase {
					t.Errorf("err = %v, want a *WriteError at %v", err, tc.phase)
				}
				assertContent(t, target, "old")
				assertNoTempLeak(t, dir)
			})
		}
	}
}

func TestWithDataMode_RefusesASymlinkTarget(t *testing.T) {
	for _, form := range writeForms() {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			target := filepath.Join(dir, "real")
			if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			_, err := form.write(t.Context(), root, dir, "link", []byte("new"), WithDataMode(0o644))
			if !errors.Is(err, ErrSymlinkTarget) {
				t.Fatalf("%s = %v, want ErrSymlinkTarget", form.name, err)
			}
			assertContent(t, target, "old")
		})
	}
}

// A probe stands in for a WithDataMode write: a mode the filesystem did not
// store passes, any other chmod failure fails at create.
func TestProbeWritable_WithDataMode(t *testing.T) {
	t.Run("mode not stored", func(t *testing.T) {
		stubEnforceMode(t)
		res, err := ProbeWritable(t.Context(), t.TempDir(), WithDataMode(0o644))
		if err != nil || !res.OK() {
			t.Fatalf("ProbeWritable = (%+v, %v), want OK", res, err)
		}
	})
	t.Run("chmod refused", func(t *testing.T) {
		stubChmodErrno(t, syscall.EIO)
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir, WithDataMode(0o644))
		if err != nil {
			t.Fatalf("ProbeWritable = %v, want a result", err)
		}
		if res.Phase != ProbePhaseCreate || !errors.Is(res.Err, syscall.EIO) {
			t.Errorf("ProbeWritable = %+v, want ProbePhaseCreate over EIO", res)
		}
		assertNoTempLeak(t, dir)
	})
}
