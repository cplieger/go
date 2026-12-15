//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestWithDataMode_PublishesTheModeAndReportsItsReach(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want *Reach
	}{
		{"0600", 0o600, nil},
		{"0400", 0o400, nil},
		{"0644", 0o644, &Reach{Kind: ReachFile, Principals: PrincipalModeBits}},
		{"0604", 0o604, &Reach{Kind: ReachFile, Principals: PrincipalModeBits}},
	} {
		for _, form := range writeForms() {
			t.Run(tc.name+" "+form.name, func(t *testing.T) {
				withUmask(t, 0o077)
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

func TestResultReach_IsNilWithoutWithDataMode(t *testing.T) {
	for name, opts := range map[string][]WriteOption{
		"no mode option":             nil,
		"WithMode(0o644)":            {WithMode(0o644)},
		"WithDataMode then WithMode": {WithDataMode(0o644), WithMode(0o644)},
	} {
		for _, form := range writeForms() {
			t.Run(name+" "+form.name, func(t *testing.T) {
				root, dir := openTestRoot(t)
				res, err := form.write(t.Context(), root, dir, "f", []byte("x"), opts...)
				if err != nil {
					t.Fatalf("%s = %v, want nil", form.name, err)
				}
				if res.Reach != nil {
					t.Errorf("Result.Reach = %v, want nil", *res.Reach)
				}
			})
		}
	}
}

// WithMode after WithDataMode proves its owner-only staging file again, so a
// filesystem that does not store the mode fails the write; the reverse order
// does not.
func TestWithDataMode_AndWithModeReplaceEachOther(t *testing.T) {
	t.Run("WithMode last", func(t *testing.T) {
		stubEnforceMode(t)
		_, err := WriteFile(t.Context(), filepath.Join(t.TempDir(), "f"), []byte("x"), WithDataMode(0o644), WithMode(0o600))
		if !errors.Is(err, ErrModeNotStored) {
			t.Fatalf("WriteFile = %v, want ErrModeNotStored", err)
		}
	})
	t.Run("WithDataMode last", func(t *testing.T) {
		stubEnforceMode(t)
		res, err := WriteFile(t.Context(), filepath.Join(t.TempDir(), "f"), []byte("x"), WithMode(0o600), WithDataMode(0o644))
		if err != nil {
			t.Fatalf("WriteFile = %v, want nil", err)
		}
		if res.Reach == nil || res.Reach.Kind != ReachUnproven {
			t.Errorf("Result.Reach = %v, want Kind ReachUnproven", res.Reach)
		}
	})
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

// A chmod the filesystem refuses outright still fails the write, at whichever
// of the two chmods it happens, and leaves no temp and the old target.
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
				orig := enforceMode
				t.Cleanup(func() { enforceMode = orig })
				calls := 0
				enforceMode = func(f *os.File, want os.FileMode) (os.FileMode, error) {
					calls++
					if calls == tc.failAt {
						return 0, fs.ErrPermission
					}
					return orig(f, want)
				}
				root, dir := openTestRoot(t)
				target := filepath.Join(dir, "data")
				if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := form.write(t.Context(), root, dir, "data", []byte("new"), WithDataMode(0o644))
				if !errors.Is(err, fs.ErrPermission) {
					t.Fatalf("%s = %v, want fs.ErrPermission", form.name, err)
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
// store passes, a chmod it refuses fails at create.
func TestProbeWritable_WithDataMode(t *testing.T) {
	t.Run("mode not stored", func(t *testing.T) {
		stubEnforceMode(t)
		res, err := ProbeWritable(t.Context(), t.TempDir(), WithDataMode(0o644))
		if err != nil || !res.OK() {
			t.Fatalf("ProbeWritable = (%+v, %v), want OK", res, err)
		}
	})
	t.Run("chmod refused", func(t *testing.T) {
		orig := enforceMode
		t.Cleanup(func() { enforceMode = orig })
		enforceMode = func(*os.File, os.FileMode) (os.FileMode, error) { return 0, fs.ErrPermission }
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), dir, WithDataMode(0o644))
		if err != nil {
			t.Fatalf("ProbeWritable = %v, want a result", err)
		}
		if res.Phase != ProbePhaseCreate || !errors.Is(res.Err, fs.ErrPermission) {
			t.Errorf("ProbeWritable = %+v, want ProbePhaseCreate over fs.ErrPermission", res)
		}
		assertNoTempLeak(t, dir)
	})
}
