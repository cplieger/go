package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fillDescriptors lowers the soft descriptor limit a little above the lowest
// free descriptor and fills every slot below it, so any further open fails
// with EMFILE until release, which closes the fillers and restores the limit.
// Process state: callers must not run in parallel.
func fillDescriptors(t *testing.T) (release func()) {
	t.Helper()
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	low := syscall.Rlimit{Cur: min(uint64(f.Fd())+16, lim.Cur), Max: lim.Max}
	_ = f.Close()
	var fillers []*os.File
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		for _, f := range fillers {
			_ = f.Close()
		}
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
			t.Errorf("restore the descriptor limit: %v", err)
		}
	}
	t.Cleanup(release)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("fill the descriptor table: %v", err)
			}
			break
		}
		fillers = append(fillers, f)
	}
	return release
}

// A process at its descriptor limit right after a level's create still
// removes the level whose open that limit refused: the rollback goes through
// descriptors held since before the create, so a retry does not take an
// unproven level as pre-existing. Serial: levelCreatedHook and the process's
// descriptor limit are process state.
func TestMkdirMode_ALevelRefusedAtTheDescriptorLimitIsRemoved(t *testing.T) {
	for _, tc := range []struct{ name, rel string }{
		{"direct child", "a"},
		{"nested", filepath.Join("p", "a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			if tc.rel != "a" {
				mkdirStat(t, filepath.Join(dir, "p"))
			}
			release := func() {}
			t.Cleanup(func() { release() })
			orig := levelCreatedHook
			t.Cleanup(func() { levelCreatedHook = orig })
			levelCreatedHook = func() { release = fillDescriptors(t) }
			_, err := WriteFileInRoot(t.Context(), root, filepath.Join(tc.rel, "f.txt"), []byte("x"), WithMkdirMode(0o750))
			release()
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("WriteFileInRoot() = %v, want EMFILE", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, tc.rel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("after the refused open, lstat = %v, want the level gone", err)
			}
		})
	}
}

// A process at its descriptor limit right after a private create removes the
// leaf it could not open, so a retry, here once descriptors are back, creates
// it afresh instead of finding a leaf it never judged. Serial:
// privateDirCreatedHook and the process's descriptor limit are process state.
func TestEnsurePrivateDir_ALeafRefusedAtTheDescriptorLimitIsRemoved(t *testing.T) {
	forms := map[string]func(t *testing.T, dir string) (PrivateDirResult, error){
		"EnsurePrivateDir": func(_ *testing.T, dir string) (PrivateDirResult, error) {
			return EnsurePrivateDir(filepath.Join(dir, "keys"))
		},
		"EnsurePrivateDirInRoot": func(t *testing.T, dir string) (PrivateDirResult, error) {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			return EnsurePrivateDirInRoot(root, "keys")
		},
	}
	for name, ensure := range forms {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			release := func() {}
			t.Cleanup(func() { release() })
			orig := privateDirCreatedHook
			t.Cleanup(func() { privateDirCreatedHook = orig })
			privateDirCreatedHook = func(string) { release = fillDescriptors(t) }
			_, err := ensure(t, dir)
			release()
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("%s() = %v, want EMFILE", name, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "keys")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("after the refused open, lstat = %v, want the leaf gone", err)
			}
			privateDirCreatedHook = orig
			if res, err := ensure(t, dir); err != nil || !res.Created {
				t.Errorf("the retry = %+v, %v; want a new directory", res, err)
			}
		})
	}
}
