package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
