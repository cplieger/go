package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// The readable leaf open is the kernel's no-follow openat(2) on the pin, so a
// link at the name is refused there and never followed.
func TestRootedDirForms_OpenTheLeafWithNoFollowInTheKernel(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "sub"), 0o700)
			orig := openatLeaf
			t.Cleanup(func() { openatLeaf = orig })
			var reads []int
			openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
				if path == "sub" && flags&oPath == 0 {
					reads = append(reads, flags)
				}
				return orig(dirfd, path, flags, mode)
			}
			if err := form.call(root, "sub"); err != nil {
				t.Fatalf("%s(sub) = %v, want nil", form.name, err)
			}
			const want = syscall.O_NOFOLLOW | syscall.O_DIRECTORY
			if len(reads) != 1 || reads[0]&want != want || reads[0]&syscall.O_ACCMODE != syscall.O_RDONLY {
				t.Errorf("readable opens of sub = %#x, want one O_RDONLY with O_NOFOLLOW|O_DIRECTORY", reads)
			}
		})
	}
}

// The lstat's O_PATH handle on the leaf is still open, on the leaf, when the
// readable open runs, so the inode number the compare reads cannot have been
// freed and reused in between.
func TestRootedDirForms_HoldTheLstatHandleUntilTheOpen(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			sub := filepath.Join(dir, "sub")
			mkdirExact(t, sub, 0o700)
			var want syscall.Stat_t
			if err := syscall.Stat(sub, &want); err != nil {
				t.Fatal(err)
			}
			orig := openatLeaf
			t.Cleanup(func() { openatLeaf = orig })
			held, checked := -1, false
			openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
				if path == "sub" && flags&oPath == 0 {
					var st syscall.Stat_t
					checked = true
					if held < 0 || syscall.Fstat(held, &st) != nil || st.Ino != want.Ino || st.Dev != want.Dev {
						t.Errorf("at the readable open of sub, the lstat's handle %d is not open on sub", held)
					}
				}
				fd, err := orig(dirfd, path, flags, mode)
				if path == "sub" && flags&oPath != 0 && held < 0 {
					held = fd
				}
				return fd, err
			}
			if err := form.call(root, "sub"); err != nil {
				t.Fatalf("%s(sub) = %v, want nil", form.name, err)
			}
			if !checked {
				t.Errorf("%s(sub) made no readable open of sub", form.name)
			}
		})
	}
}

// A leaf the lstat saw that is gone once its readable open fails, whatever
// the open's errno, changed during the call: ErrRaced, holding that errno.
func TestRootedDirForms_AFailedOpenOfALeafNowGoneIsErrRaced(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EIO, syscall.ESTALE} {
		for _, form := range rootedDirForms {
			t.Run(form.name+" "+errno.Error(), func(t *testing.T) {
				root, dir := openPrivateTestRoot(t)
				sub := filepath.Join(dir, "sub")
				mkdirExact(t, sub, 0o700)
				orig := openatLeaf
				t.Cleanup(func() { openatLeaf = orig })
				openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
					if path == "sub" && flags&oPath == 0 {
						if err := os.Remove(sub); err != nil {
							t.Error(err)
						}
						return -1, errno
					}
					return orig(dirfd, path, flags, mode)
				}
				if err := form.call(root, "sub"); !errors.Is(err, ErrRaced) || !errors.Is(err, errno) {
					t.Errorf("%s(sub) = %v, want ErrRaced holding %v", form.name, err, errno)
				}
			})
		}
	}
}

// A leaf whose final lookup fails with an errno that says nothing of the name,
// and that the lookup after finds gone, changed during the call: ErrRaced,
// holding that errno.
func TestRootedDirForms_AFailedFinalLookupOfALeafNowGoneIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			sub := filepath.Join(dir, "sub")
			mkdirExact(t, sub, 0o700)
			confirming := false
			confirmPinHook = func(string) { confirming = true }
			t.Cleanup(func() { confirmPinHook = nil })
			orig := openatLeaf
			t.Cleanup(func() { openatLeaf = orig })
			openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
				if path == "sub" && flags&oPath != 0 && confirming {
					confirming = false
					if err := os.Remove(sub); err != nil {
						t.Error(err)
					}
					return -1, syscall.EIO
				}
				return orig(dirfd, path, flags, mode)
			}
			if err := form.call(root, "sub"); !errors.Is(err, ErrRaced) || !errors.Is(err, syscall.EIO) {
				t.Errorf("%s(sub) = %v, want ErrRaced holding EIO", form.name, err)
			}
		})
	}
}

// A leaf the ensure's mkdir found whose lstat fails with an errno that says
// nothing of the name, and that the lookup after finds gone, changed during
// the call: ErrRaced, holding that errno.
func TestEnsureDataDirInRoot_AFoundLeafWhoseLstatFailsAndIsGoneIsErrRaced(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	data := filepath.Join(dir, "data")
	mkdirExact(t, data, 0o700)
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	failed := false
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "data" && flags&oPath != 0 && !failed {
			failed = true
			if err := os.Remove(data); err != nil {
				t.Error(err)
			}
			return -1, syscall.EIO
		}
		return orig(dirfd, path, flags, mode)
	}
	if _, err := EnsureDataDirInRoot(root, "data"); !errors.Is(err, ErrRaced) || !errors.Is(err, syscall.EIO) {
		t.Errorf("EnsureDataDirInRoot(data) = %v, want ErrRaced holding EIO", err)
	}
}

// An open that finds nothing at a name the lstat proved a directory, and the
// lookup after finds again, changed during the call: ErrRaced, still matching
// fs.ErrNotExist, never a missing name.
func TestRootedDirForms_AnOpenThatFindsNothingOfALeafStillThereIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "sub"), 0o700)
			orig := openatLeaf
			t.Cleanup(func() { openatLeaf = orig })
			openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
				if path == "sub" && flags&oPath == 0 {
					return -1, syscall.ENOENT
				}
				return orig(dirfd, path, flags, mode)
			}
			if err := form.call(root, "sub"); !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s(sub) = %v, want ErrRaced matching fs.ErrNotExist", form.name, err)
			}
		})
	}
}

// A leaf the ensure's mkdir found that is gone at its lstat changed during the
// call: ErrRaced, which is safe to retry, not a missing name.
func TestEnsureDataDirInRoot_AFoundLeafGoneAtItsLstatIsErrRaced(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	data := filepath.Join(dir, "data")
	mkdirExact(t, data, 0o700)
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "data" && flags&oPath != 0 {
			if err := os.Remove(data); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Error(err)
			}
		}
		return orig(dirfd, path, flags, mode)
	}
	_, err := EnsureDataDirInRoot(root, "data")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("EnsureDataDirInRoot(data) = %v, want ErrRaced matching fs.ErrNotExist", err)
	}
}

// A parent swapped during the ensure's sync for one the caller cannot search
// is ErrRaced, not the permission error a leaf lookup there would give: the
// final lookup compares the parent before it looks the leaf up.
func TestEnsureDataDirInRoot_ParentSwappedForAnUnsearchableOneIsErrRaced(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	own := ownDir(t, base)
	p := filepath.Join(own, "p")
	mkdirExact(t, p, 0o700)
	root := mustOpenRoot(t, own)
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error {
		mustRename(t, p, p+".old")
		mkdirExact(t, p, 0o700)
		mkdirExact(t, filepath.Join(p, "data"), 0o700)
		closeDir(t, p)
		return orig(d)
	}
	if _, err := EnsureDataDirInRoot(root, "p/data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced", err)
	}
}

// On Linux the leaf is opened with no link followed in the kernel, so a link
// planted after the lstat is refused even when it leads back to the same
// directory, which an identity check alone would pass.
func TestRootedDirForms_RefuseALinkToTheSameDirectoryInTheKernel(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			sub := filepath.Join(dir, "sub")
			mkdirExact(t, sub, 0o700)
			withPinOpenHook(t, func(string) {
				mustRename(t, sub, sub+".real")
				if err := os.Symlink("sub.real", sub); err != nil {
					t.Fatal(err)
				}
			})
			if err := form.call(root, "sub"); !errors.Is(err, ErrRaced) {
				t.Errorf("%s(sub) = %v, want ErrRaced", form.name, err)
			}
		})
	}
}

// A held parent the caller can search but not read: the checks need only
// search there, as the absolute forms do, and the ensure, which must read the
// parent to sync it, refuses before it creates anything.
func TestRootedDirForms_SearchOnlyParent(t *testing.T) {
	base, ok := asNobody(t, ownWorkspace, nil)
	if !ok {
		return
	}
	own := ownDir(t, base)
	held := filepath.Join(own, "held")
	mkdirExact(t, held, 0o700)
	mkdirExact(t, filepath.Join(held, "data"), 0o700)
	if err := os.Chmod(held, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(held, 0o700) })
	root := mustOpenRoot(t, own)
	withoutLists(t)

	if err := CheckPrivateDirInRoot(root, "held/data"); err != nil {
		t.Errorf("CheckPrivateDirInRoot(held/data) = %v, want nil", err)
	}
	if reach, err := CheckDataDirInRoot(root, "held/data"); err != nil || reach != nil {
		t.Errorf("CheckDataDirInRoot(held/data) = (%v, %v), want (nil, nil)", reach, err)
	}
	for _, name := range []string{"held/data", "held/new"} {
		_, err := EnsureDataDirInRoot(root, name)
		assertPlainPermission(t, "EnsureDataDirInRoot("+name+")", err)
	}
	assertNotExist(t, filepath.Join(held, "new"))
}

// rootedDirForms are the rooted directory forms, which resolve names and
// refuse alike.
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
	{"EnsurePrivateDirInRoot", true, func(root *os.Root, name string) error {
		_, err := EnsurePrivateDirInRoot(root, name, WithLogger(slog.New(slog.DiscardHandler)))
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
				assertOnlyPath(t, form.name+"("+tc.name+")", err, tc.name)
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

// A leaf removed between its lstat and its open changed during the call:
// ErrRaced, still matching fs.ErrNotExist, never a plain missing name.
func TestRootedDirForms_LeafGoneAtTheOpenIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			sub := filepath.Join(dir, "sub")
			mkdirExact(t, sub, 0o700)
			withPinOpenHook(t, func(string) {
				if err := os.Remove(sub); err != nil {
					t.Error(err)
				}
			})
			err := form.call(root, "sub")
			if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s(sub) = %v, want ErrRaced matching fs.ErrNotExist", form.name, err)
			}
		})
	}
}

// A leaf moved, with its identity, into a new parent at the same name once
// the final lookup pinned the parent is ErrRaced: that lookup reads the leaf
// through the parent it pinned, never through the name again.
func TestRootedDirForms_LeafMovedDuringTheFinalLookupIsErrRaced(t *testing.T) {
	for _, form := range rootedDirForms {
		t.Run(form.name, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			p := filepath.Join(dir, "p")
			mkdirExact(t, p, 0o700)
			mkdirExact(t, filepath.Join(p, "sub"), 0o700)
			confirmPinHook = func(string) {
				mustRename(t, p, p+".old")
				mkdirExact(t, p, 0o700)
				mustRename(t, filepath.Join(p+".old", "sub"), filepath.Join(p, "sub"))
			}
			t.Cleanup(func() { confirmPinHook = nil })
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

// A parent moved aside once the ensure made its leaf, and replaced at its
// name, is still the parent the ensure syncs, through the handle it pinned
// and never by name, and the final lookup then finds another parent there:
// ErrRaced.
func TestEnsureDataDirInRoot_SyncsThePinnedParentAfterASwap(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	p := filepath.Join(dir, "p")
	mkdirExact(t, p, 0o700)
	pinned, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	privateDirCreatedHook = func(string) {
		mustRename(t, p, p+".old")
		mkdirExact(t, p, 0o700)
	}
	t.Cleanup(func() { privateDirCreatedHook = nil })
	synced := stubSyncDirFile(t, nil)
	if _, err := EnsureDataDirInRoot(root, "p/data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced", err)
	}
	if got := synced(); len(got) != 1 || !os.SameFile(got[0], pinned) {
		t.Errorf("synced %d dirs, want the pinned parent alone", len(got))
	}
}

// A parent replaced during the ensure's sync by a link that leads out of the
// root fails the final pin with os.Root's own refusal, which says the name
// changed: ErrRaced, holding that refusal.
func TestEnsureDataDirInRoot_ParentReplacedByALinkOutOfTheRootIsErrRaced(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	p := filepath.Join(dir, "p")
	mkdirExact(t, p, 0o700)
	away := t.TempDir()
	mkdirExact(t, filepath.Join(away, "data"), 0o700)
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error {
		mustRename(t, p, p+".old")
		if err := os.Symlink(away, p); err != nil {
			t.Fatal(err)
		}
		return orig(d)
	}
	if _, err := EnsureDataDirInRoot(root, "p/data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced", err)
	}
}

// A parent moved away during the ensure's sync is gone at the final lookup:
// ErrRaced, matching fs.ErrNotExist, and every name the error carries is the
// caller's, never the parent the package derived from it.
func TestEnsureDataDirInRoot_ParentGoneBeforeTheFinalLookupNamesTheCallersName(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	p := filepath.Join(dir, "p")
	mkdirExact(t, p, 0o700)
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error {
		mustRename(t, p, p+".old")
		return orig(d)
	}
	_, err := EnsureDataDirInRoot(root, "p/data")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced matching fs.ErrNotExist", err)
	}
	if name, ok := FailedName(err); !ok || name != "p/data" {
		t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, "p/data")
	}
	assertOnlyPath(t, "EnsureDataDirInRoot(p/data)", err, "p/data")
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

// A directory the ensure created that a link or a file replaced before its
// lstat was swapped, not found that way: ErrRaced, keeping the type class.
func TestEnsureDataDirInRoot_ACreatedLeafReplacedIsErrRaced(t *testing.T) {
	for _, tc := range []struct {
		what    string
		replace func(t *testing.T, path string)
		class   error
	}{
		{"by a link", func(t *testing.T, path string) {
			if err := os.Symlink("elsewhere", path); err != nil {
				t.Error(err)
			}
		}, ErrSymlinkTarget},
		{"by a file", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Error(err)
			}
		}, ErrNotDirectory},
	} {
		t.Run(tc.what, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			privateDirCreatedHook = func(name string) {
				if err := root.Remove(name); err != nil {
					t.Error(err)
				}
				tc.replace(t, filepath.Join(dir, name))
			}
			t.Cleanup(func() { privateDirCreatedHook = nil })
			_, err := EnsureDataDirInRoot(root, "data")
			if !errors.Is(err, ErrRaced) || !errors.Is(err, tc.class) {
				t.Errorf("EnsureDataDirInRoot(data) = %v, want ErrRaced matching %v", err, tc.class)
			}
		})
	}
}

// A hard chmod failure on a created leaf names the caller's name, relative to
// root, and holds no path but that name, whatever name the leaf's descriptor
// carries on this platform, for a root opened as "." too: there EnforceMode's
// cleaned name is the caller's while its cause keeps the descriptor's.
func TestEnsureDataDirInRoot_AHardChmodFailureNamesTheCallersName(t *testing.T) {
	for _, tc := range []struct {
		what string
		dot  bool
	}{{"a root opened by its path", false}, {"a root opened as .", true}} {
		t.Run(tc.what, func(t *testing.T) {
			root, dir := openPrivateTestRoot(t)
			mkdirExact(t, filepath.Join(dir, "p"), 0o700)
			if tc.dot {
				t.Chdir(dir)
				var err error
				if root, err = os.OpenRoot("."); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = root.Close() })
			}
			orig := enforceMode
			t.Cleanup(func() { enforceMode = orig })
			enforceMode = func(f *os.File, _ os.FileMode, _ string) (os.FileMode, error) {
				return 0, nameOSErr(filepath.Clean(f.Name()), "chmod the open file", &fs.PathError{Op: "fchmod", Path: f.Name(), Err: syscall.EIO})
			}
			_, err := EnsureDataDirInRoot(root, "p/data")
			if !errors.Is(err, syscall.EIO) {
				t.Fatalf("EnsureDataDirInRoot(p/data) = %v, want EIO", err)
			}
			if name, ok := FailedName(err); !ok || name != "p/data" {
				t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, "p/data")
			}
			assertOnlyPath(t, "EnsureDataDirInRoot(p/data)", err, "p/data")
		})
	}
}

// verdictErr names a verdict failure on a leaf whose descriptor carries this
// package's join with root.Name(), as the leaf's does off Linux, by the
// caller's name and reduces its cause, one already named by the caller's
// name included. It passes an error that holds no cause, and any error on a
// descriptor that carries the caller's name, as it is.
func TestRootedDir_VerdictErrNamesTheCallersName(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "p"), 0o700)
	mkdirExact(t, filepath.Join(dir, "p", "data"), 0o700)
	f, err := openDirInRoot(root, childDirOpenName("p")+string(filepath.Separator)+"data")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	joined := &rootedDir{f: f, clean: "p/data"}
	for what, in := range map[string]error{
		"EnforceMode's error":                         nameOSErr(filepath.Clean(f.Name()), "chmod the open file", &fs.PathError{Op: "fchmod", Path: f.Name(), Err: syscall.EIO}),
		"EnforceMode's error under the caller's name": nameOSErr("p/data", "chmod the open file", &fs.PathError{Op: "fchmod", Path: f.Name(), Err: syscall.EIO}),
		"a descriptor error":                          &fs.PathError{Op: "fstat", Path: f.Name(), Err: syscall.EIO},
	} {
		got := joined.verdictErr(in)
		if name, ok := FailedName(got); !ok || name != "p/data" || !errors.Is(got, syscall.EIO) {
			t.Errorf("%s: verdictErr = %v (FailedName %q, %t), want EIO named %q", what, got, name, ok, "p/data")
		}
		if _, ok := errors.AsType[*fs.PathError](got); ok {
			t.Errorf("%s: verdictErr = %v, want no *fs.PathError in the chain", what, got)
		}
	}
	owned := &NotOwnedError{name: new("p/data"), Owner: 1, EUID: 2}
	if got := joined.verdictErr(owned); got != owned {
		t.Errorf("verdictErr(an error named p/data) = %v, want it unchanged", got)
	}
	t.Chdir(dir)
	named, err := os.Open("p/data")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = named.Close() })
	carried := &rootedDir{f: named, clean: "p/data"}
	in := &fs.PathError{Op: "fstat", Path: "p/data", Err: syscall.EIO}
	if got := carried.verdictErr(in); got != in {
		t.Errorf("verdictErr on a descriptor named p/data = %v, want the error unchanged", got)
	}
}

// A failed sync names the parent, relative to root, and leaves the directory.
// Every failure of the readable pin's sync is ErrParentNotSynced, which is
// safe to retry, a permission errno included; its cause keeps the errno and
// holds no path.
func TestEnsureDataDirInRoot_ParentNotSyncedNamesTheParent(t *testing.T) {
	failures := map[string]struct{ err, is error }{
		"an injected failure": {errInjectedSync, errInjectedSync},
		"a permission errno":  {syscall.EACCES, syscall.EACCES},
		"a path error":        {&fs.PathError{Op: "fsync", Path: "p/./.", Err: syscall.EIO}, syscall.EIO},
	}
	for name, parent := range map[string]string{"data": ".", "p/data": "p"} {
		for what, failure := range failures {
			t.Run(name+", "+what, func(t *testing.T) {
				root, dir := openPrivateTestRoot(t)
				mkdirExact(t, filepath.Join(dir, "p"), 0o700)
				stubSyncDirFile(t, failure.err)

				reach, err := EnsureDataDirInRoot(root, name)
				if !errors.Is(err, ErrParentNotSynced) || !errors.Is(err, failure.is) || reach != nil {
					t.Fatalf("EnsureDataDirInRoot(%s) = (%v, %v), want (nil, ErrParentNotSynced holding %v)", name, reach, err, failure.is)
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
