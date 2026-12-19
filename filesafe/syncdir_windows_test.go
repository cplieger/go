package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Windows has no directory sync, so SyncDir flushes nothing and reports
// Durable false with a nil error. It still runs the same directory lookup and
// refusal as unix, so a caller gets one contract on every platform and only
// the durability result differs.
func TestSyncDir_WindowsNoSyncButSameRefusals(t *testing.T) {
	t.Run("a real directory reports not durable with a nil error", func(t *testing.T) {
		res, err := SyncDir(t.TempDir())
		if err != nil {
			t.Fatalf("SyncDir(dir) = %v, want nil error", err)
		}
		if res.Durable {
			t.Errorf("SyncDir(dir).Durable = true, want false on Windows")
		}
	})

	t.Run("in root dot reports not durable with a nil error", func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		res, err := SyncDirInRoot(root, ".")
		if err != nil {
			t.Fatalf("SyncDirInRoot(.) = %v, want nil error", err)
		}
		if res.Durable {
			t.Errorf("SyncDirInRoot(.).Durable = true, want false on Windows")
		}
	})

	t.Run("a regular file is not a directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "f.txt")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed write = %v", err)
		}
		if _, err := SyncDir(path); !errors.Is(err, ErrNotDirectory) {
			t.Errorf("SyncDir(regular file) = %v, want ErrNotDirectory", err)
		}
	})

	t.Run("a missing name is not exist", func(t *testing.T) {
		if _, err := SyncDir(filepath.Join(t.TempDir(), "absent")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("SyncDir(absent) = %v, want fs.ErrNotExist", err)
		}
	})

	t.Run("an escaping name is refused", func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()
		res, err := SyncDirInRoot(root, "../outside")
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("SyncDirInRoot(../outside) = %v, want ErrUnsafePath", err)
		}
		if res.Durable {
			t.Errorf("SyncDirInRoot(../outside).Durable = true, want false")
		}
	})

	t.Run("a final directory symlink is refused by both forms", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatalf("mkdir = %v", err)
		}
		link := filepath.Join(dir, "link")
		symlinkOrSkip(t, target, link)
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		if _, err := SyncDir(link); !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDir(a directory symlink) = %v, want ErrSymlinkTarget", err)
		}
		if _, err := SyncDirInRoot(root, "link"); !errors.Is(err, ErrSymlinkTarget) {
			t.Errorf("SyncDirInRoot(a directory symlink) = %v, want ErrSymlinkTarget", err)
		}
	})

	t.Run("a junction is not a directory for either form", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatalf("mkdir = %v", err)
		}
		junction := filepath.Join(dir, "junction")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J = %v: %s", err, out)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot = %v", err)
		}
		defer root.Close()

		if _, err := SyncDir(junction); !errors.Is(err, ErrNotDirectory) {
			t.Errorf("SyncDir(a junction) = %v, want ErrNotDirectory", err)
		}
		if _, err := SyncDirInRoot(root, "junction"); !errors.Is(err, ErrNotDirectory) {
			t.Errorf("SyncDirInRoot(a junction) = %v, want ErrNotDirectory", err)
		}
	})
}

// reparseDirInfo is an os.FileInfo for a directory carrying an arbitrary
// reparse tag. os.Lstat reports such a directory with ModeDir, because only a
// name surrogate becomes ModeIrregular (os/types_windows.go), and nothing
// available to a test creates one tag at will, so the predicate is checked
// through the value it reads.
type reparseDirInfo struct{ attrs uint32 }

func (reparseDirInfo) Name() string       { return "reparse" }
func (reparseDirInfo) Size() int64        { return 0 }
func (reparseDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (reparseDirInfo) ModTime() time.Time { return time.Time{} }
func (reparseDirInfo) IsDir() bool        { return true }
func (r reparseDirInfo) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: r.attrs}
}

var _ os.FileInfo = reparseDirInfo{}

// A reparse directory that is not a name surrogate reaches the target check
// wearing ModeDir, so the symlink and IsDir arms both pass it. Flushing one
// would acknowledge whatever it redirects to, which is not the directory the
// caller named, and every reparse tag behaves that way rather than only the
// junction a test can create.
func TestCheckSyncDirTarget_RefusesARemainingReparseDirectory(t *testing.T) {
	const name = "reparse"

	t.Run("any reparse tag is not a directory", func(t *testing.T) {
		stat := func(string) (os.FileInfo, error) {
			return reparseDirInfo{attrs: syscall.FILE_ATTRIBUTE_DIRECTORY | syscall.FILE_ATTRIBUTE_REPARSE_POINT}, nil
		}
		fi, err := checkSyncDirTarget(name, stat)
		if fi != nil {
			t.Errorf("checkSyncDirTarget returned a FileInfo for a reparse directory, want nil")
		}
		if !errors.Is(err, ErrNotDirectory) {
			t.Fatalf("checkSyncDirTarget(a reparse directory) = %v, want ErrNotDirectory", err)
		}
		nd, ok := errors.AsType[*NotDirectoryError](err)
		if !ok || nd.Name() != name {
			t.Errorf("errors.As *NotDirectoryError = %v (ok %v), want one naming %q", nd, ok, name)
		}
	})

	t.Run("a plain directory passes and is returned", func(t *testing.T) {
		stat := func(string) (os.FileInfo, error) {
			return reparseDirInfo{attrs: syscall.FILE_ATTRIBUTE_DIRECTORY}, nil
		}
		fi, err := checkSyncDirTarget(name, stat)
		if err != nil {
			t.Fatalf("checkSyncDirTarget(a plain directory) = %v, want nil", err)
		}
		if fi == nil || !fi.IsDir() {
			t.Errorf("checkSyncDirTarget returned %v, want the directory it inspected", fi)
		}
	})
}
