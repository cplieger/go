//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// assertReach fails unless got is want, nil standing for the owner alone.
// Off Linux no list is read, so a proven want stands for ReachUnproven with
// the same classes; Android builds Linux's files, so it reads lists too.
func assertReach(t *testing.T, got, want *Reach) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "android" && (want == nil || want.Kind != ReachUnproven) {
		unproven := Reach{Kind: ReachUnproven}
		if want != nil {
			unproven.Principals = want.Principals
		}
		want = &unproven
	}
	switch {
	case want == nil && got != nil:
		t.Errorf("reach = %v, want nil (owner only)", *got)
	case want != nil && got == nil:
		t.Errorf("reach = nil, want %v", *want)
	case want != nil && *got != *want:
		t.Errorf("reach = %+v, want %+v", *got, *want)
	}
}

func TestCheckDataDir_ReportsReachByModeBits(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want *Reach
	}{
		{"0700", 0o700, nil},
		{"0750", 0o750, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits}},
		{"0701", 0o701, &Reach{Kind: ReachDir, Principals: PrincipalOtherBits}},
		{"0755", 0o755, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits | PrincipalOtherBits}},
		{"setgid 0700", os.ModeSetgid | 0o700, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutLists(t)
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, tc.mode)
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			assertReach(t, got, tc.want)
		})
	}
}

func TestCheckDataDir_RefusesOnlyRedirects(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	mkdirExact(t, target, 0o700)
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		want error
	}{
		{"a symlink", link, ErrSymlinkTarget},
		{"a file", file, ErrNotDirectory},
		{"a missing name", filepath.Join(base, "missing"), fs.ErrNotExist},
		{"an empty path", "", ErrEmptyPath},
		{"a relative path", "data", ErrUnsafePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reach, err := CheckDataDir(tc.path)
			if !errors.Is(err, tc.want) || reach != nil {
				t.Fatalf("CheckDataDir = (%v, %v), want (nil, %v)", reach, err, tc.want)
			}
			if tc.path != "" && strings.Contains(err.Error(), base) {
				t.Errorf("Error() = %q, want no path", err)
			}
		})
	}
	t.Run("another owner", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs privilege to create a directory owned by another uid")
		}
		dir := filepath.Join(t.TempDir(), "foreign")
		mkdirExact(t, dir, 0o755)
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckDataDir(dir); !errors.Is(err, ErrNotOwned) {
			t.Errorf("CheckDataDir(foreign-owned) = %v, want ErrNotOwned", err)
		}
	})
}

func TestEnsureDataDir_CreatesAt0700AndSyncsTheParent(t *testing.T) {
	withUmask(t, 0o022)
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	synced := recordFsyncDir(t)

	reach, err := EnsureDataDir(dir)
	if err != nil {
		t.Fatalf("EnsureDataDir = %v, want nil", err)
	}
	assertReach(t, reach, nil)
	assertDirMode(t, dir, 0o700)
	if got, want := synced(), []string{parent}; !slices.Equal(got, want) {
		t.Errorf("synced dirs = %q, want %q", got, want)
	}
}

func TestEnsureDataDir_ReportsAFoundDirectoryAsItIs(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	mkdirExact(t, dir, 0o755)
	synced := recordFsyncDir(t)
	withoutLists(t)

	reach, err := EnsureDataDir(dir)
	if err != nil {
		t.Fatalf("EnsureDataDir = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits | PrincipalOtherBits})
	assertDirMode(t, dir, 0o755)
	if got, want := synced(), []string{parent}; !slices.Equal(got, want) {
		t.Errorf("synced dirs = %q, want %q", got, want)
	}
}

// A created directory whose 0700 was not stored has a reach the mode bits
// cannot show, which is a warning and never a refusal.
func TestEnsureDataDir_ReportsAModeNotStoredAsUnproven(t *testing.T) {
	asked := stubEnforceMode(t)
	dir := filepath.Join(t.TempDir(), "data")

	reach, err := EnsureDataDir(dir)
	if err != nil {
		t.Fatalf("EnsureDataDir = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachUnproven})
	if got := asked(); !slices.Equal(got, []os.FileMode{0o700}) {
		t.Errorf("enforceMode asked %v, want [0700]", got)
	}
}

// EPERM on the chmod of a directory this call created is a filesystem
// refusing the mode, so it is reported like a mode not stored.
func TestEnsureDataDir_ReportsAChmodEPERMAsUnproven(t *testing.T) {
	stubChmodErrno(t, syscall.EPERM)

	reach, err := EnsureDataDir(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("EnsureDataDir = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachUnproven})
}

func TestEnsureDataDir_ReturnsAnotherChmodFailure(t *testing.T) {
	stubChmodErrno(t, syscall.EIO)

	reach, err := EnsureDataDir(filepath.Join(t.TempDir(), "data"))
	if !errors.Is(err, syscall.EIO) || reach != nil {
		t.Fatalf("EnsureDataDir = (%v, %v), want (nil, EIO)", reach, err)
	}
}

func TestEnsureDataDir_ParentNotSyncedLeavesTheDirectory(t *testing.T) {
	stubFsyncDir(t, func(string) error { return errInjectedSync })
	dir := filepath.Join(t.TempDir(), "data")

	reach, err := EnsureDataDir(dir)
	if !errors.Is(err, ErrParentNotSynced) || reach != nil {
		t.Fatalf("EnsureDataDir = (%v, %v), want (nil, ErrParentNotSynced)", reach, err)
	}
	if fi, statErr := os.Lstat(dir); statErr != nil || !fi.IsDir() {
		t.Errorf("Lstat = (%v, %v), want the directory left in place", fi, statErr)
	}
}

func TestEnsureDataDir_RefusesOnlyRedirects(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		want error
	}{
		{"a symlink", link, ErrSymlinkTarget},
		{"a file", file, ErrNotDirectory},
		{"a missing parent", filepath.Join(base, "missing", "data"), fs.ErrNotExist},
		{"an empty path", "", ErrEmptyPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reach, err := EnsureDataDir(tc.path)
			if !errors.Is(err, tc.want) || reach != nil {
				t.Fatalf("EnsureDataDir = (%v, %v), want (nil, %v)", reach, err, tc.want)
			}
			if tc.path != "" && strings.Contains(err.Error(), base) {
				t.Errorf("Error() = %q, want no path", err)
			}
		})
	}
}

func TestCheckDataFile_ReportsReachByModeBits(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want *Reach
	}{
		{"0600", 0o600, nil},
		{"0700", 0o700, nil},
		{"0644", 0o644, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits | PrincipalOtherBits}},
		{"0640", 0o640, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits}},
		{"0604", 0o604, &Reach{Kind: ReachFile, Principals: PrincipalOtherBits}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutLists(t)
			f, _ := openFileAt(t, tc.mode)
			got, err := CheckDataFile(f)
			if err != nil {
				t.Fatalf("CheckDataFile = %v, want nil", err)
			}
			assertReach(t, got, tc.want)
		})
	}
}

func TestCheckDataFile_RefusesOnlyRedirects(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if reach, err := CheckDataFile(nil); !errors.Is(err, ErrUnsafePath) || reach != nil {
			t.Errorf("CheckDataFile(nil) = (%v, %v), want (nil, ErrUnsafePath)", reach, err)
		}
	})
	t.Run("a directory", func(t *testing.T) {
		dir := t.TempDir()
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		reach, err := CheckDataFile(f)
		if !errors.Is(err, ErrNotRegular) || reach != nil {
			t.Fatalf("CheckDataFile = (%v, %v), want (nil, ErrNotRegular)", reach, err)
		}
		if strings.Contains(err.Error(), dir) {
			t.Errorf("Error() = %q, want no path", err)
		}
	})
	t.Run("a closed file", func(t *testing.T) {
		f, path := openFileAt(t, 0o600)
		_ = f.Close()
		reach, err := CheckDataFile(f)
		if err == nil || reach != nil {
			t.Fatalf("CheckDataFile = (%v, %v), want an error", reach, err)
		}
		if strings.Contains(err.Error(), path) {
			t.Errorf("Error() = %q, want no path", err)
		}
		if name, ok := FailedName(err); !ok || name != path {
			t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, path)
		}
	})
	t.Run("another owner", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs privilege to create a file owned by another uid")
		}
		f, path := openFileAt(t, 0o644)
		if err := os.Chown(path, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckDataFile(f); !errors.Is(err, ErrNotOwned) {
			t.Errorf("CheckDataFile(foreign-owned) = %v, want ErrNotOwned", err)
		}
	})
}
