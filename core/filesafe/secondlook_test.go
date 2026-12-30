package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A name that was there at the first look and is gone at the open and after it changed
// during the call: a retry gives the clear answer, that nothing is there.
func TestOpens_ANameThatVanishesDuringTheCallIsErrRaced(t *testing.T) {
	for form, open := range map[string]func(root *os.Root, dir string) error{
		"OpenRegularInRootNoFollow": func(root *os.Root, _ string) error { _, _, err := OpenRegularInRootNoFollow(root, "gone"); return err },
		"OpenParentInRoot":          func(root *os.Root, _ string) error { _, _, err := OpenParentInRoot(root, "gone/x"); return err },
		"RemoveFileInRoot":          func(root *os.Root, _ string) error { return RemoveFileInRoot(root, "gone/x") },
		"OpenRootNoFollow":          func(_ *os.Root, dir string) error { _, err := OpenRootNoFollow(filepath.Join(dir, "gone")); return err },
	} {
		t.Run(form, func(t *testing.T) {
			root, dir := openTestRoot(t)
			gone := filepath.Join(dir, "gone")
			if form == "OpenRegularInRootNoFollow" {
				if err := os.WriteFile(gone, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				mkdirExact(t, gone, 0o700)
			}
			withPinOpenHook(t, func(string) {
				if err := os.Remove(gone); err != nil {
					t.Error(err)
				}
			})
			if err := open(root, dir); !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s = %v, want ErrRaced holding fs.ErrNotExist", form, err)
			}
			pinOpenHook = nil
			if err := open(root, dir); errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s again = %v, want fs.ErrNotExist alone", form, err)
			}
		})
	}
}

func TestRacedLookup_ReadsTheSecondLook(t *testing.T) {
	t.Parallel()
	const secondLook = "a second look at the name"
	for name, tc := range map[string]struct {
		open, look error
		raced      bool
	}{
		"denied, and gone after":        {open: syscall.EACCES, look: syscall.ENOENT, raced: true},
		"missing, and unreadable after": {open: syscall.ENOENT, look: syscall.EIO},
		"no descriptor for either":      {open: syscall.EMFILE, look: syscall.EMFILE},
	} {
		look := func() (os.FileInfo, error) {
			return nil, &fs.PathError{Op: "lstat", Path: "tok3n-abc123", Err: tc.look}
		}
		err := racedLookup(look, "f", nil, tc.open)
		if errors.Is(err, ErrRaced) != tc.raced || !errors.Is(err, tc.open) || !errors.Is(err, tc.look) {
			t.Errorf("%s: %v, want it to hold %v and %v, and ErrRaced: %v", name, err, tc.open, tc.look, tc.raced)
		}
		if strings.Contains(err.Error(), secondLook) == tc.raced {
			t.Errorf("%s: the text is %q, want the second look named only where it failed", name, err)
		}
		if _, held := errors.AsType[*fs.PathError](err); held {
			t.Errorf("%s: the error holds the path of the second look", name)
		}
		if got, _ := FailedName(err); got != "f" {
			t.Errorf("%s: FailedName = %q, want f", name, got)
		}
	}
}

// The failed second look is named through the public calls, over the file and over a
// folder on the way to it.
func TestOpens_NameTheSecondLookThatFailed(t *testing.T) {
	root, dir := openTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "d"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	opened := false
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		switch {
		case path == "f" && flags&oPath == 0:
			opened = true
			return -1, syscall.ENOENT
		case path == "f" && opened:
			return -1, syscall.EIO
		case path == "d":
			_ = root.Close() // so that the look at d after this open fails
			return -1, syscall.EMFILE
		}
		return orig(dirfd, path, flags, mode)
	}
	_, _, fileErr := OpenRegularInRootNoFollow(root, "f")
	pinned, err := root.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	root = pinned
	_, dirErr := pinChildInRoot(pinned, "d")
	for what, tc := range map[string]struct {
		err  error
		look error
	}{
		"a file":   {fileErr, syscall.EIO},
		"a folder": {dirErr, os.ErrClosed},
	} {
		if errors.Is(tc.err, ErrRaced) || !errors.Is(tc.err, tc.look) || !strings.Contains(tc.err.Error(), secondLookFailed) {
			t.Errorf("%s: %v, want the failed second look named, holding %v, and no ErrRaced", what, tc.err, tc.look)
		}
	}
}
