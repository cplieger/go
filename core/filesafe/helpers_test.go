package filesafe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// The test binary starts itself with childJob set for what needs a second
// process: to be killed, to hold a lock, to run into a limit.
const childJob, childDir = "FILESAFE_TEST_JOB", "FILESAFE_TEST_DIR"

func TestMain(m *testing.M) {
	if job := os.Getenv(childJob); job != "" {
		if err := childJobs[job](os.Getenv(childDir)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var childJobs = map[string]func(dir string) error{
	"write":  childWrites,
	"lock":   childLocks,
	"count":  childCounts,
	"capped": childCapped,
}

func child(t *testing.T, job, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), childJob+"="+job, childDir+"="+dir)
	cmd.Stderr = os.Stderr
	return cmd
}

// startChild starts a child and waits for its first byte, its sign that it is
// at work.
func startChild(t *testing.T, job, dir string) *exec.Cmd {
	t.Helper()
	cmd := child(t, job, dir)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	_, err = out.Read(make([]byte, 1))
	must(t, err)
	return cmd
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// wantErr checks the reason of an error and that it is Go's own with the full
// path.
func wantErr(t *testing.T, err, want error, path string) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("error %v, want %v", err, want)
		return
	}
	if pe, ok := err.(*fs.PathError); !ok || pe.Path != path {
		t.Errorf("error %#v, want an *fs.PathError for %s", err, path)
	}
}

func open(t *testing.T, path string) *Dir {
	t.Helper()
	d, err := Open(path)
	must(t, err)
	t.Cleanup(func() { d.Close() })
	return d
}

func put(t *testing.T, path, content string) string {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("%s holds %q (%v), want %q", path, got, err, want)
	}
}

func wantMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	must(t, err)
	if info.Mode().Perm() != want {
		t.Errorf("%s has the rights %o, want %o", path, info.Mode().Perm(), want)
	}
}

func temps(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		if IsTemp(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func wantNoTemp(t *testing.T, dir string) {
	t.Helper()
	if left := temps(t, dir); len(left) > 0 {
		t.Errorf("left over in %s: %v", dir, left)
	}
}

func umask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

// needRoot skips a test that has to make files of another user.
func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("only root can give a file away")
	}
}

const stranger = 65534

// asStranger runs fn with the rights another user has on files. They belong
// to the thread, which ends with the goroutine as it stays locked.
func asStranger(t *testing.T, fn func()) {
	t.Helper()
	needRoot(t)
	done := make(chan error)
	go func() {
		runtime.LockOSThread()
		err := errors.Join(syscall.Setfsgid(stranger), syscall.Setfsuid(stranger))
		if err == nil {
			fn()
		}
		done <- err
	}()
	must(t, <-done)
}

// letIn is a t.TempDir the stranger can enter. TMPDIR may be closed to others.
func letIn(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "filesafe-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	must(t, os.Chmod(dir, 0o755))
	return dir
}

// oddities are the things that are no regular file, by the refusal they earn.
// Each opens or blocks in its own way.
func oddities(t *testing.T, dir string) map[string]error {
	t.Helper()
	put(t, filepath.Join(dir, "target"), "target")
	must(t, os.Symlink("target", filepath.Join(dir, "link")))
	must(t, os.Symlink(put(t, filepath.Join(t.TempDir(), "outside"), "outside"), filepath.Join(dir, "link-out")))
	must(t, os.Symlink("nothing", filepath.Join(dir, "link-dangling")))
	must(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))
	must(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	// The path of a socket is short, so bind it from inside the folder.
	l, err := net.Listen("unix", shortPath(t, dir)+"/socket")
	must(t, err)
	t.Cleanup(func() { l.Close() })
	return map[string]error{
		"link": ErrLink, "link-out": ErrLink, "link-dangling": ErrLink,
		"folder": ErrNotFile, "pipe": ErrNotFile, "socket": ErrNotFile,
	}
}

func shortPath(t *testing.T, dir string) string {
	t.Helper()
	f, err := os.Open(dir)
	must(t, err)
	t.Cleanup(func() { f.Close() })
	return "/proc/self/fd/" + strconv.Itoa(int(f.Fd()))
}

// failSync lets the sync of a folder or of a file fail and reports each call.
// Tests that use it cannot run in parallel.
func failSync(t *testing.T, fail func(isDir bool) error) {
	t.Helper()
	t.Cleanup(func() { syncFile = (*os.File).Sync })
	syncFile = func(f *os.File) error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if err := fail(info.IsDir()); err != nil {
			return &fs.PathError{Op: "sync", Path: f.Name(), Err: err}
		}
		return f.Sync()
	}
}

func onlyFolders(err error) func(bool) error {
	return func(isDir bool) error {
		if isDir {
			return err
		}
		return nil
	}
}

func soon(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// version is a content that proves by itself which one it is and that it is
// whole: a number and then a body made from it.
func version(n int) []byte {
	return append(fmt.Appendf(nil, "%d\n", n), bytes.Repeat([]byte{byte('a' + n%26)}, 100_000+n%7*10_000)...)
}

func wantWhole(t *testing.T, content []byte) {
	t.Helper()
	head, _, _ := bytes.Cut(content, []byte("\n"))
	n, err := strconv.Atoi(string(head))
	if err != nil || !bytes.Equal(content, version(n)) {
		t.Errorf("a file of %d bytes starting %q is not whole", len(content), head)
	}
}
