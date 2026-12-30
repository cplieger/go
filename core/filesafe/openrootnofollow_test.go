package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The folder is handed back as it is: a wide mode, another owner and a link above it are
// somebody's choice.
func TestOpenRootNoFollow_OpensTheFolderAsItIs(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "export")
	mkdirExact(t, dir, 0o777)
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, int(strangerUID), -1); err != nil {
			t.Fatal(err)
		}
	}
	above := filepath.Join(t.TempDir(), "mount")
	if err := os.Symlink(parent, above); err != nil {
		t.Fatal(err)
	}
	owner := mustStat(t, dir).Uid
	for name, given := range map[string]string{
		"its path":                 dir,
		"a path with a slash":      dir + "/",
		"a path through a link":    filepath.Join(above, "export"),
		"a path that goes back up": dir + "/sub/..",
	} {
		held, err := OpenRootNoFollow(given)
		if err != nil {
			t.Errorf("OpenRootNoFollow by %s = %v, want the folder", name, err)
			continue
		}
		if !writeThrough(t, held, dir) {
			t.Errorf("OpenRootNoFollow by %s opened another folder", name)
		}
		_ = held.Close()
	}
	if permOf(t, dir) != 0o777 || mustStat(t, dir).Uid != owner {
		t.Errorf("the folder has mode %#o and owner %d now, want it unchanged", permOf(t, dir), mustStat(t, dir).Uid)
	}
}

func TestOpenRootNoFollow_OpensTheTop(t *testing.T) {
	t.Parallel()
	held, err := OpenRootNoFollow("/")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	got, err := held.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	if want := lstatT(t, "/"); !os.SameFile(got, want) {
		t.Error("OpenRootNoFollow(/) opened another folder")
	}
}

func TestOpenRootNoFollow_Refuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	if err := errors.Join(
		os.WriteFile(at("file"), nil, 0o600),
		os.Symlink(t.TempDir(), at("link")),
		os.Symlink("nowhere", at("dangling")),
		syscall.Mkfifo(at("fifo"), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		want  error
		given string
		named bool
	}{
		"a link to a folder":      {ErrSymlinkTarget, at("link"), true},
		"a link with a slash":     {ErrSymlinkTarget, at("link") + "/", true},
		"a link to nothing":       {ErrSymlinkTarget, at("dangling"), true},
		"a file":                  {ErrNotDirectory, at("file"), true},
		"a FIFO":                  {ErrNotDirectory, at("fifo"), true},
		"nothing":                 {fs.ErrNotExist, at("missing"), true},
		"a name below a FIFO":     {syscall.ENOTDIR, at("fifo/sub"), true},
		"a relative path":         {ErrUnsafePath, "export", true},
		"no path":                 {ErrEmptyPath, "", false},
		"a path with a NUL in it": {ErrUnsafePath, dir + "\x00", false},
	} {
		held, err := OpenRootNoFollow(tc.given)
		if !errors.Is(err, tc.want) || held != nil {
			t.Errorf("OpenRootNoFollow of %s = %v, %v; want %v and no folder", name, held, err, tc.want)
			continue
		}
		if got, _ := FailedName(err); tc.named && got != filepath.Clean(tc.given) {
			t.Errorf("FailedName for %s = %q, want the path that was given", name, got)
		}
		if strings.Contains(err.Error(), dir) {
			t.Errorf("the refusal of %s holds the path: %v", name, err)
		}
	}
	_, err := OpenRootNoFollow(at("file"))
	if nd, ok := errors.AsType[*NotDirectoryError](err); !ok || !nd.Mode.IsRegular() || nd.Name() != at("file") {
		t.Errorf("the refusal of a file = %+v, want a *NotDirectoryError with its mode and path", nd)
	}
	if _, err := os.Lstat(at("missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder is there now (%v), want nothing made", err)
	}
}

// What takes the name during the call is judged by a second look, and a link is never
// followed, not even one that leads back to the very folder that was looked at.
func TestOpenRootNoFollow_TheNameChangesDuringTheCall(t *testing.T) {
	other := t.TempDir()
	for moment, install := range map[string]func(*testing.T, func(string)){
		"before the open":      withPinOpenHook,
		"after the first open": withPinConfirmedHook,
	} {
		for what, tc := range map[string]struct {
			put  func(dir string) error
			want error
		}{
			"another folder":              {func(dir string) error { return os.Mkdir(dir, 0o700) }, nil},
			"a link to another folder":    {func(dir string) error { return os.Symlink(other, dir) }, ErrSymlinkTarget},
			"a link to the folder it was": {func(dir string) error { return os.Symlink("moved", dir) }, ErrSymlinkTarget},
			"a FIFO":                      {func(dir string) error { return syscall.Mkfifo(dir, 0o600) }, ErrNotDirectory},
			"nothing":                     {func(string) error { return nil }, fs.ErrNotExist},
		} {
			t.Run(moment+", "+what, func(t *testing.T) {
				parent := t.TempDir()
				dir := filepath.Join(parent, "export")
				mkdirExact(t, dir, 0o700)
				var once sync.Once
				install(t, func(string) {
					once.Do(func() {
						if err := errors.Join(os.Rename(dir, filepath.Join(parent, "moved")), tc.put(dir)); err != nil {
							t.Error(err)
						}
					})
				})
				held, err := OpenRootNoFollow(dir)
				if tc.want == nil {
					if err != nil {
						t.Fatalf("OpenRootNoFollow = %v, want the folder that is there now", err)
					}
					defer held.Close()
					now, nowErr := os.Lstat(dir)
					opened, openedErr := held.Stat(".")
					if errors.Join(nowErr, openedErr) != nil || !os.SameFile(now, opened) {
						t.Errorf("the folder handed out is not the one at the name (%v, %v)", nowErr, openedErr)
					}
					return
				}
				if !errors.Is(err, tc.want) || held != nil {
					t.Errorf("OpenRootNoFollow = %v, %v; want %v and no folder", held, err, tc.want)
				}
				if name, _ := FailedName(err); name != dir {
					t.Errorf("FailedName = %q, want %q", name, dir)
				}
			})
		}
	}
}

// A name that changes under the second look too is a race that the caller hears of.
func TestOpenRootNoFollow_TheNameKeepsChanging(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "export")
	mkdirExact(t, dir, 0o700)
	swaps := 0
	withPinOpenHook(t, func(string) {
		swaps++
		if err := errors.Join(os.Rename(dir, filepath.Join(parent, strconv.Itoa(swaps))), os.Mkdir(dir, 0o700)); err != nil {
			t.Error(err)
		}
	})
	if held, err := OpenRootNoFollow(dir); !errors.Is(err, ErrRaced) || held != nil || swaps != 2 {
		t.Errorf("OpenRootNoFollow = %v, %v after %d looks; want ErrRaced and no folder after two", held, err, swaps)
	}
}
