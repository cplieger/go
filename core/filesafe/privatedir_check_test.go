package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// openPrivateTestRoot makes a 0700 directory and opens it as a root.
func openPrivateTestRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	mkdirExact(t, dir, 0o700)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want fs.ErrNotExist: nothing may be created", path, err)
	}
}

func TestCheckDataDir_SyncsNothing(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	synced := stubSyncDirFile(t, nil)
	if _, err := CheckDataDir(dir); err != nil {
		t.Errorf("CheckDataDir = %v, want nil", err)
	}
	if _, err := CheckDataDirInRoot(root, "."); err != nil {
		t.Errorf("CheckDataDirInRoot(.) = %v, want nil", err)
	}
	if got := synced(); len(got) != 0 {
		t.Errorf("synced %d dirs, want none", len(got))
	}
}

func TestCheckDataDir_AMissingNameCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")

	if _, err := CheckDataDir(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("CheckDataDir = %v, want fs.ErrNotExist", err)
	}
	assertNotExist(t, dir)
}

// A wide mode on an owned directory can be deliberate: every form reports it,
// sticky bit or not, under a name it cleans, and none changes it.
func TestDirForms_ReportAWideModeAndLeaveIt(t *testing.T) {
	withoutLists(t)
	root, parent := openPrivateTestRoot(t)
	for form, call := range map[string]func(name string) (*Reach, error){
		"CheckDataDir":         func(name string) (*Reach, error) { return CheckDataDir(filepath.Join(parent, name) + "/") },
		"CheckDataDirInRoot":   func(name string) (*Reach, error) { return CheckDataDirInRoot(root, "./"+name) },
		"OpenPrivateDir":       func(name string) (*Reach, error) { return judged(OpenPrivateDir(filepath.Join(parent, name) + "/")) },
		"OpenPrivateDirInRoot": func(name string) (*Reach, error) { return judged(OpenPrivateDirInRoot(root, "./"+name)) },
		"OpenDataDir":          func(name string) (*Reach, error) { return judged(OpenDataDir(filepath.Join(parent, name) + "/")) },
		"OpenDataDirInRoot":    func(name string) (*Reach, error) { return judged(OpenDataDirInRoot(root, "./"+name)) },
	} {
		for mode, classes := range map[os.FileMode]PrincipalClass{
			0o770:                 PrincipalGroupBits,
			0o750:                 PrincipalGroupBits,
			0o710:                 PrincipalGroupBits,
			0o707:                 PrincipalOtherBits,
			0o705:                 PrincipalOtherBits,
			0o704:                 PrincipalOtherBits,
			0o701:                 PrincipalOtherBits,
			os.ModeSticky | 0o770: PrincipalGroupBits,
		} {
			t.Run(form+" "+octalMode(mode), func(t *testing.T) {
				name := form + octalMode(mode)
				mkdirExact(t, filepath.Join(parent, name), mode)
				reach, err := call(name)
				if err != nil {
					t.Fatalf("%s = %v, want nil", form, err)
				}
				assertReach(t, reach, &Reach{Kind: ReachDir, Principals: classes})
				if got := permOf(t, filepath.Join(parent, name)); got != mode {
					t.Errorf("mode after the call = %s, want %s unchanged", octalMode(got), octalMode(mode))
				}
			})
		}
	}
}
