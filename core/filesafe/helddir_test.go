package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// openForms are the four calls on the same place: name inside parent.
func openForms(t *testing.T, parent string) map[string]func(name string) (*os.Root, *Reach, error) {
	t.Helper()
	root, err := os.OpenRoot(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return map[string]func(string) (*os.Root, *Reach, error){
		"OpenPrivateDir":       func(name string) (*os.Root, *Reach, error) { return OpenPrivateDir(filepath.Join(parent, name)) },
		"OpenDataDir":          func(name string) (*os.Root, *Reach, error) { return OpenDataDir(filepath.Join(parent, name)) },
		"OpenPrivateDirInRoot": func(name string) (*os.Root, *Reach, error) { return OpenPrivateDirInRoot(root, name) },
		"OpenDataDirInRoot":    func(name string) (*os.Root, *Reach, error) { return OpenDataDirInRoot(root, name) },
	}
}

// writeThrough puts a file into held and reports whether dir has it.
func writeThrough(t *testing.T, held *os.Root, dir string) bool {
	t.Helper()
	path := filepath.Join(dir, "key")
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("the folder has the file already")
	}
	if err := held.WriteFile("key", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return os.Remove(path) == nil
}

func TestOpenDirs_makeFindAndHandBackOpen(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	for form, open := range openForms(t, parent) {
		dir := filepath.Join(parent, form)
		held, reach, err := open(form)
		if err != nil {
			t.Fatalf("%s of a missing folder = %v", form, err)
		}
		if want, err := CheckDataDir(dir); err != nil || permOf(t, dir) != privateDirMode || !reflect.DeepEqual(reach, want) {
			t.Errorf("%s made a folder of mode %#o with the reach %v; want 0700 and %v (%v)", form, permOf(t, dir), reach, want, err)
		}
		if !writeThrough(t, held, dir) {
			t.Errorf("%s handed back another folder", form)
		}
		_ = held.Close()

		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		held, reach, err = open(form)
		if err != nil {
			t.Fatalf("%s of a folder that is there = %v", form, err)
		}
		if permOf(t, dir) != 0o755 || !reach.Anyone() {
			t.Errorf("%s of a 0755 folder left it %#o with the reach %v; want it unchanged and told", form, permOf(t, dir), reach)
		}
		_ = held.Close()
	}
}

func TestOpenDirs_refuse(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	if err := os.WriteFile(filepath.Join(parent, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(parent, "link")); err != nil {
		t.Fatal(err)
	}
	for form, open := range openForms(t, parent) {
		for name, want := range map[string]error{
			"file":         ErrNotDirectory,
			"link":         ErrSymlinkTarget,
			"missing/leaf": fs.ErrNotExist,
		} {
			if held, reach, err := open(name); !errors.Is(err, want) || held != nil || reach != nil {
				t.Errorf("%s of %s = %v, %v, %v; want %v alone", form, name, held, reach, err, want)
			}
		}
	}
	for form, open := range map[string]func() (*os.Root, *Reach, error){
		"OpenPrivateDir of a relative path": func() (*os.Root, *Reach, error) { return OpenPrivateDir("keys") },
		"OpenDataDir of a relative path":    func() (*os.Root, *Reach, error) { return OpenDataDir("data") },
		"OpenPrivateDirInRoot without one":  func() (*os.Root, *Reach, error) { return OpenPrivateDirInRoot(nil, "keys") },
		"OpenDataDirInRoot without one":     func() (*os.Root, *Reach, error) { return OpenDataDirInRoot(nil, "data") },
	} {
		if _, _, err := open(); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("%s = %v, want ErrUnsafePath", form, err)
		}
	}
}

// "." is the root's own folder, and nothing is made or changed.
func TestOpenDirsInRoot_theRootItself(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "own")
	mkdirExact(t, parent, 0o750)
	forms := openForms(t, parent)
	for _, form := range []string{"OpenPrivateDirInRoot", "OpenDataDirInRoot"} {
		held, reach, err := forms[form](".")
		if err != nil {
			t.Fatalf("%s = %v", form, err)
		}
		if reach == nil || permOf(t, parent) != 0o750 || !writeThrough(t, held, parent) {
			t.Errorf("%s of the root: reach %v, mode %#o; want its group told and the folder as it was", form, reach, permOf(t, parent))
		}
		_ = held.Close()
	}
}

// What takes the name after the verdict is never handed out, and never waited for.
func TestOpenDirs_theNameChangesAfterTheVerdict(t *testing.T) {
	parent, other := t.TempDir(), t.TempDir()
	t.Cleanup(func() { holdHook = nil })
	for form, open := range openForms(t, parent) {
		dir := filepath.Join(parent, form)
		for what, put := range map[string]func() error{
			"another folder":           func() error { return os.Mkdir(dir, 0o777) },
			"a link to another folder": func() error { return os.Symlink(other, dir) },
			"a FIFO":                   func() error { return syscall.Mkfifo(dir, 0o600) },
			"nothing":                  func() error { return nil },
		} {
			holdHook = func(string) {
				if err := errors.Join(os.Remove(dir), put()); err != nil {
					t.Error(err)
				}
			}
			if held, _, err := open(form); !errors.Is(err, ErrRaced) || held != nil {
				t.Errorf("%s with %s at the name = %v, %v; want ErrRaced and no folder", form, what, held, err)
			}
			_ = os.Remove(dir)
		}
	}
}
