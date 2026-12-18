//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// rootedDirForms are the three rooted directory forms, which resolve names
// and refuse alike.
var rootedDirForms = []struct {
	name   string
	ensure bool
	call   func(root *os.Root, name string) error
}{
	{"CheckPrivateDirInRoot", false, CheckPrivateDirInRoot},
	{"CheckDataDirInRoot", false, func(root *os.Root, name string) error {
		_, err := CheckDataDirInRoot(root, name)
		return err
	}},
	{"EnsureDataDirInRoot", true, func(root *os.Root, name string) error {
		_, err := EnsureDataDirInRoot(root, name)
		return err
	}},
}

func TestRootedDirForms_ResolveNamesAsCheckPrivateDirInRoot(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "a"), 0o700)
			mkdirExact(t, filepath.Join(dir, "a", "sub"), 0o700)
			if err := os.Symlink("a", filepath.Join(dir, "via")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("a/sub", filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name string
				want error
			}{
				{".", nil},
				{"a", nil},
				{"a/sub", nil},
				{"via/sub", nil},
				{"link", ErrSymlinkTarget},
				{"file", ErrNotDirectory},
				{"missing/sub", fs.ErrNotExist},
			} {
				err := form.call(root, tc.name)
				if !errors.Is(err, tc.want) {
					t.Errorf("%s(%s) = %v, want %v", form.name, tc.name, err, tc.want)
				}
				if name, ok := FailedName(err); tc.want != nil && (!ok || name != tc.name) {
					t.Errorf("%s(%s): FailedName = (%q, %t), want (%q, true)", form.name, tc.name, name, ok, tc.name)
				}
			}
			if !form.ensure {
				if err := form.call(root, "absent"); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s(absent) = %v, want fs.ErrNotExist", form.name, err)
				}
				assertNotExist(t, filepath.Join(dir, "absent"))
			}
		})
	}
}

// A name that cleans to ".." is refused before any lookup: on a closed root
// any lookup would fail with fs.ErrClosed instead.
func TestRootedDirForms_RefuseANameOutsideTheRootBeforeAnyLookup(t *testing.T) {
	root, _ := openPrivateTestRoot(t)
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	for _, form := range rootedDirForms {
		for _, name := range []string{"..", "../x", "a/../.."} {
			err := form.call(root, name)
			if !errors.Is(err, ErrUnsafePath) || errors.Is(err, fs.ErrClosed) {
				t.Errorf("%s(%s) = %v, want ErrUnsafePath before any lookup", form.name, name, err)
			}
		}
	}
}

func TestRootedDirForms_RejectBadArguments(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	for _, form := range rootedDirForms {
		for _, tc := range []struct {
			root *os.Root
			name string
			want error
		}{
			{nil, ".", ErrUnsafePath},
			{root, "", ErrEmptyPath},
			{root, dir, ErrUnsafePath},
			{root, "a\x00b", ErrUnsafePath},
		} {
			if err := form.call(tc.root, tc.name); !errors.Is(err, tc.want) {
				t.Errorf("%s(%q) = %v, want %v", form.name, tc.name, err, tc.want)
			}
		}
	}
}

// A leaf swapped between its lstat and its open for another directory that
// passes every check is ErrRaced, since only the identity check catches it.
func TestRootedDirForms_SwappedLeafIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "p"), 0o700)
			sub := filepath.Join(dir, "p", "sub")
			mkdirExact(t, sub, 0o700)
			withPinOpenHook(t, func(string) {
				mustRename(t, sub, sub+".old")
				mkdirExact(t, sub, 0o700)
			})
			if err := form.call(root, "p/sub"); !errors.Is(err, ErrRaced) {
				t.Errorf("%s(p/sub) = %v, want ErrRaced", form.name, err)
			}
		})
	}
}

// A leaf the ensure created and that was swapped before its open keeps its
// mode: 0700 is set only on the directory the open proved it created.
func TestEnsureDataDirInRoot_SetsNoModeOnASwappedLeaf(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	data := filepath.Join(dir, "data")
	withPinOpenHook(t, func(string) {
		mustRename(t, data, data+".made")
		mkdirExact(t, data, 0o755)
	})
	if _, err := EnsureDataDirInRoot(root, "data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(data) = %v, want ErrRaced", err)
	}
	assertDirMode(t, data, 0o755)
}

// A parent moved aside after the pin and replaced by one whose leaf passes
// every check is ErrRaced: the verdict on the pinned leaf never speaks for
// the replacement.
func TestRootedDirForms_ParentSwappedAfterThePinIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			p := filepath.Join(dir, "p")
			mkdirExact(t, p, 0o700)
			mkdirExact(t, filepath.Join(p, "sub"), 0o700)
			withPinOpenHook(t, func(string) {
				mustRename(t, p, p+".old")
				mkdirExact(t, p, 0o700)
				mkdirExact(t, filepath.Join(p, "sub"), 0o700)
			})
			if err := form.call(root, "p/sub"); !errors.Is(err, ErrRaced) {
				t.Errorf("%s(p/sub) = %v, want ErrRaced", form.name, err)
			}
		})
	}
}

func TestRootedDirForms_RefuseAnotherOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown to another user needs root")
	}
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			sub := filepath.Join(dir, "foreign")
			mkdirExact(t, sub, 0o700)
			if err := os.Chown(sub, int(strangerUID), int(strangerUID)); err != nil {
				t.Fatal(err)
			}
			if err := form.call(root, "foreign"); !errors.Is(err, ErrNotOwned) {
				t.Errorf("%s(foreign) = %v, want ErrNotOwned", form.name, err)
			}
		})
	}
}

func TestCheckDataDirInRoot_ReportsReachByModeBits(t *testing.T) {
	withoutLists(t)
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "data"), 0o750)
	reach, err := CheckDataDirInRoot(root, "data")
	if err != nil {
		t.Fatalf("CheckDataDirInRoot(data) = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits})
	if err := os.Chmod(dir, 0o705); err != nil {
		t.Fatal(err)
	}
	if reach, err = CheckDataDirInRoot(root, "."); err != nil {
		t.Fatalf("CheckDataDirInRoot(.) = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalOtherBits})
}

// sameDirs reports whether got holds exactly the directories at paths, in
// order.
func sameDirs(t *testing.T, got []os.FileInfo, paths ...string) bool {
	t.Helper()
	if len(got) != len(paths) {
		return false
	}
	for i, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(fi, got[i]) {
			return false
		}
	}
	return true
}

func TestEnsureDataDirInRoot_CreatesAt0700AndSyncsTheParent(t *testing.T) {
	withUmask(t, 0o022)
	for _, name := range []string{"data", "p/data"} {
		t.Run(name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "p"), 0o700)
			synced := stubSyncDirFile(t, nil)

			reach, err := EnsureDataDirInRoot(root, name)
			if err != nil {
				t.Fatalf("EnsureDataDirInRoot(%s) = %v, want nil", name, err)
			}
			assertReach(t, reach, nil)
			assertDirMode(t, filepath.Join(dir, name), 0o700)
			if parent := filepath.Dir(filepath.Join(dir, name)); !sameDirs(t, synced(), parent) {
				t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
			}
		})
	}
}

func TestEnsureDataDirInRoot_ReportsAFoundDirectoryAsItIs(t *testing.T) {
	withoutLists(t)
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "data"), 0o755)
	synced := stubSyncDirFile(t, nil)

	reach, err := EnsureDataDirInRoot(root, "data")
	if err != nil {
		t.Fatalf("EnsureDataDirInRoot = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits | PrincipalOtherBits})
	assertDirMode(t, filepath.Join(dir, "data"), 0o755)
	if !sameDirs(t, synced(), dir) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), dir)
	}
}

// "." judges root's own directory: no create, chmod or sync.
func TestEnsureDataDirInRoot_JudgesTheRootAsItIs(t *testing.T) {
	withoutLists(t)
	root, dir := openPrivateTestRoot(t)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	synced := stubSyncDirFile(t, nil)
	asked := stubEnforceMode(t)

	reach, err := EnsureDataDirInRoot(root, ".")
	if err != nil {
		t.Fatalf("EnsureDataDirInRoot(.) = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits})
	assertDirMode(t, dir, 0o750)
	if got := synced(); len(got) != 0 {
		t.Errorf("synced %d dirs, want none", len(got))
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("enforceMode asked %v, want nothing", got)
	}
}

// A created directory whose 0700 was not stored has a reach the mode bits
// cannot show, which is a warning and never a refusal.
func TestEnsureDataDirInRoot_ReportsAModeNotStoredAsUnproven(t *testing.T) {
	asked := stubEnforceMode(t)
	root, _ := openPrivateTestRoot(t)

	reach, err := EnsureDataDirInRoot(root, "data")
	if err != nil {
		t.Fatalf("EnsureDataDirInRoot = %v, want nil", err)
	}
	assertReach(t, reach, &Reach{Kind: ReachUnproven})
	if got := asked(); !slices.Equal(got, []os.FileMode{0o700}) {
		t.Errorf("enforceMode asked %v, want [0700]", got)
	}
}

// A leaf moved with its identity into a new parent at the same name while the
// ensure syncs the old one is ErrRaced: the synced parent no longer holds it.
func TestEnsureDataDirInRoot_ParentSwappedDuringTheSyncIsErrRaced(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	p := filepath.Join(dir, "p")
	mkdirExact(t, p, 0o700)
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error {
		mustRename(t, p, p+".old")
		mkdirExact(t, p, 0o700)
		mustRename(t, filepath.Join(p+".old", "data"), filepath.Join(p, "data"))
		return orig(d)
	}
	if _, err := EnsureDataDirInRoot(root, "p/data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced", err)
	}
}

// A directory the ensure created that is gone before its lstat is ErrRaced,
// which a retry cures, not a missing name.
func TestEnsureDataDirInRoot_ACreatedLeafThatVanishesIsErrRaced(t *testing.T) {
	root, _ := openPrivateTestRoot(t)
	privateDirCreatedHook = func(name string) {
		if err := root.Remove(name); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { privateDirCreatedHook = nil })
	if _, err := EnsureDataDirInRoot(root, "data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(data) = %v, want ErrRaced", err)
	}
}

// A failed sync names the parent, relative to root, and leaves the directory.
// Every failure of the readable pin's sync is one a retry can cure, a
// permission errno included, and its cause holds no path.
func TestEnsureDataDirInRoot_ParentNotSyncedNamesTheParent(t *testing.T) {
	failures := map[string]error{
		"an injected failure": errInjectedSync,
		"a permission errno":  syscall.EACCES,
		"a path error":        &fs.PathError{Op: "fsync", Path: "p/./.", Err: syscall.EIO},
	}
	for name, parent := range map[string]string{"data": ".", "p/data": "p"} {
		for what, failure := range failures {
			t.Run(name+", "+what, func(t *testing.T) {
				root, dir := openPrivateTestRoot(t)
				mkdirExact(t, filepath.Join(dir, "p"), 0o700)
				stubSyncDirFile(t, failure)

				reach, err := EnsureDataDirInRoot(root, name)
				if !errors.Is(err, ErrParentNotSynced) || reach != nil {
					t.Fatalf("EnsureDataDirInRoot(%s) = (%v, %v), want (nil, ErrParentNotSynced)", name, reach, err)
				}
				if got, ok := FailedName(err); !ok || got != parent {
					t.Errorf("FailedName = (%q, %t), want (%q, true)", got, ok, parent)
				}
				if _, ok := errors.AsType[*fs.PathError](err); ok {
					t.Errorf("EnsureDataDirInRoot(%s) = %v, want no *fs.PathError in the chain", name, err)
				}
				if fi, statErr := os.Lstat(filepath.Join(dir, name)); statErr != nil || !fi.IsDir() {
					t.Errorf("Lstat = (%v, %v), want the directory left in place", fi, statErr)
				}
			})
		}
	}
}
