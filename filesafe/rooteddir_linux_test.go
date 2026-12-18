package filesafe

import (
	"errors"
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
	root := openRootAt(t, own)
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
