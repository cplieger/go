package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// assertReach fails unless got is want, nil standing for the owner alone.
func assertReach(t *testing.T, got, want *Reach) {
	t.Helper()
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

func TestOpenDataDir_CreatesAt0700AndSyncsTheParent(t *testing.T) {
	withUmask(t, 0o022)
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	synced := stubSyncDirFile(t, nil)

	reach, err := judged(OpenDataDir(dir))
	if err != nil {
		t.Fatalf("OpenDataDir = %v, want nil", err)
	}
	assertReach(t, reach, nil)
	assertDirMode(t, dir, 0o700)
	if !sameDirs(t, synced(), parent) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
	}
}

func TestOpenDataDir_ReportsAFoundDirectoryAsItIs(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	mkdirExact(t, dir, 0o755)
	synced := stubSyncDirFile(t, nil)
	withoutLists(t)

	reach, err := judged(OpenDataDir(dir))
	if err != nil {
		t.Fatalf("OpenDataDir = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits | PrincipalOtherBits})
	assertDirMode(t, dir, 0o755)
	if !sameDirs(t, synced(), parent) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
	}
}

// A created directory whose 0700 was not stored has a reach the mode bits
// cannot show, which is a warning and never a refusal.
func TestOpenDirs_ReportAModeNotStoredAsUnproven(t *testing.T) {
	for form, open := range map[string]func(dir string) (*os.Root, *Reach, error){"OpenDataDir": OpenDataDir, "OpenPrivateDir": OpenPrivateDir} {
		t.Run(form, func(t *testing.T) {
			asked := stubEnforceMode(t)
			reach, err := judged(open(filepath.Join(t.TempDir(), "made")))
			if err != nil {
				t.Fatalf("%s = %v, want nil", form, err)
			}
			assertReach(t, reach, &Reach{Kind: ReachUnproven})
			if got := asked(); !slices.Equal(got, []os.FileMode{0o700}) {
				t.Errorf("enforceMode asked %v, want [0700]", got)
			}
		})
	}
}

// EPERM on the chmod of a directory this call created is a filesystem
// refusing the mode, so it is reported like a mode not stored.
func TestOpenDataDir_ReportsAChmodEPERMAsUnproven(t *testing.T) {
	stubChmodErrno(t, syscall.EPERM)

	reach, err := judged(OpenDataDir(filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatalf("OpenDataDir = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachUnproven})
}

func TestOpenDataDir_ReturnsAnotherChmodFailure(t *testing.T) {
	stubChmodErrno(t, syscall.EIO)

	reach, err := judged(OpenDataDir(filepath.Join(t.TempDir(), "data")))
	if !errors.Is(err, syscall.EIO) || reach != nil {
		t.Fatalf("OpenDataDir = (%v, %v), want (nil, EIO)", reach, err)
	}
}

func TestOpenDataDir_ParentNotSyncedLeavesTheDirectory(t *testing.T) {
	stubSyncDirFile(t, errInjectedSync)
	dir := filepath.Join(t.TempDir(), "data")

	reach, err := judged(OpenDataDir(dir))
	if !errors.Is(err, ErrParentNotSynced) || reach != nil {
		t.Fatalf("OpenDataDir = (%v, %v), want (nil, ErrParentNotSynced)", reach, err)
	}
	if fi, statErr := os.Lstat(dir); statErr != nil || !fi.IsDir() {
		t.Errorf("Lstat = (%v, %v), want the directory left in place", fi, statErr)
	}
}

func TestOpenDataDir_RefusesOnlyRedirects(t *testing.T) {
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
			reach, err := judged(OpenDataDir(tc.path))
			if !errors.Is(err, tc.want) || reach != nil {
				t.Fatalf("OpenDataDir = (%v, %v), want (nil, %v)", reach, err, tc.want)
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
		{"0400", 0o400, nil},
		{"0200", 0o200, nil},
		{"0700", 0o700, nil},
		{"setuid 0600", os.ModeSetuid | 0o600, nil},
		{"setgid 0600", os.ModeSetgid | 0o600, nil},
		{"sticky 0600", os.ModeSticky | 0o600, nil},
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
	t.Run("a FIFO", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "p")
		if err := MkfifoForTest(fifo); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if reach, err := CheckDataFile(f); !errors.Is(err, ErrNotRegular) || reach != nil {
			t.Errorf("CheckDataFile = (%v, %v), want (nil, ErrNotRegular)", reach, err)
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
