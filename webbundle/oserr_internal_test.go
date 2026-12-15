package webbundle

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
)

// noPathError fails t unless err matches target and errors.As reaches no
// error type that holds a path.
func noPathError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("errors.Is(%v, %v) = false", err, target)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reaches a *fs.PathError in %q", err)
	}
	if _, ok := errors.AsType[*os.LinkError](err); ok {
		t.Errorf("errors.As reaches an *os.LinkError in %q", err)
	}
	if _, ok := errors.AsType[*os.SyscallError](err); ok {
		t.Errorf("errors.As reaches an *os.SyscallError in %q", err)
	}
}

func TestOsErr(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	_, openErr := os.Open(missing)
	linkErr := os.Rename(missing, filepath.Join(dir, "other"))
	for name, tc := range map[string]struct {
		err, target error
		text        string
	}{
		"PathError":    {openErr, fs.ErrNotExist, syscall.ENOENT.Error()},
		"LinkError":    {linkErr, fs.ErrNotExist, syscall.ENOENT.Error()},
		"SyscallError": {os.NewSyscallError("getwd", syscall.EACCES), fs.ErrPermission, syscall.EACCES.Error()},
		"NoErrno":      {&fs.PathError{Op: "openat", Path: missing, Err: fs.ErrInvalid}, fs.ErrInvalid, fs.ErrInvalid.Error()},
		"Wrapped":      {fmt.Errorf("x: %w", &fs.PathError{Op: "openat", Path: missing, Err: fs.ErrInvalid}), fs.ErrInvalid, fs.ErrInvalid.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := osErr(tc.err)
			noPathError(t, got, tc.target)
			if got == nil || got.Error() != tc.text {
				t.Errorf("osErr(%q) = %v, want %q", tc.err, got, tc.text)
			}
		})
	}
	t.Run("Nil", func(t *testing.T) {
		t.Parallel()
		if got := osErr(nil); got != nil {
			t.Errorf("osErr(nil) = %v, want nil", got)
		}
	})
}

func TestMessagesNameNoAbsolutePath(t *testing.T) {
	t.Parallel()
	src, out := filepath.FromSlash("/w/static-src"), filepath.FromSlash("/w/static")
	msgs := []api.Message{
		{Text: "Failed to write to output file: open " + filepath.Join(out, "assets", "app.js") + ": permission denied"},
		{Text: "Cannot read file: " + filepath.Join(src, "src", "gone.ts"), Location: &api.Location{File: "src/app.ts", Line: 2, Column: 0}},
		{Text: "Failed to create output directory: mkdir " + out + ": permission denied"},
	}
	want := "Failed to write to output file: open Config.Out/assets/app.js: permission denied; " +
		"src/app.ts:2:1: Cannot read file: src/gone.ts; " +
		"Failed to create output directory: mkdir Config.Out: permission denied"
	if got := messages(msgs, src, out); got != want {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

func TestReadShellNamesNoAbsolutePath(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows gives another errno")
	}
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "index.html"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &build{src: src}
	_, err := b.readShell("index.html")
	noPathError(t, err, syscall.EISDIR)
	if want := "webbundle: shell index.html: " + syscall.EISDIR.Error(); err == nil || err.Error() != want {
		t.Errorf("readShell = %v, want %q", err, want)
	}
}

// /proc/self/mem is a regular file whose read at offset 0 fails, as any
// user: a read error past srcFile's checks with no permission involved.
func TestReadSVGNamesNoAbsolutePath(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has /proc/self/mem")
	}
	src, err := filepath.EvalSymlinks("/proc/self")
	if err != nil {
		t.Skip(err)
	}
	b := &build{src: src}
	_, err = b.readSVG("Config.Brand.Mark", "mem", true)
	noPathError(t, err, syscall.EIO)
	if err == nil || !strings.HasPrefix(err.Error(), "webbundle: Config.Brand.Mark mem: ") || strings.Contains(err.Error(), src) {
		t.Errorf("readSVG = %v, want an error naming mem relative to Src and no absolute path", err)
	}
}

func TestTreeWriteNamesNoAbsolutePath(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows gives another errno")
	}
	out := filepath.Join(t.TempDir(), "static")
	tr, err := newTree(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.root.Close() })
	if err := tr.write("assets", []byte("x")); err != nil {
		t.Fatal(err)
	}
	err = tr.write("assets/app.js", []byte("x"))
	noPathError(t, err, fs.ErrExist)
	if err == nil || !strings.HasPrefix(err.Error(), "webbundle: Config.Out assets: ") || strings.Contains(err.Error(), out) {
		t.Errorf("write = %v, want an error naming assets in the tree and no absolute path", err)
	}
}
