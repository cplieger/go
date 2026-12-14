//go:build unix

package kirocli_test

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/kirocli"
)

// refused asserts a refusal that is not fs.ErrNotExist and names no path below the cleaned dir.
func refused(t *testing.T, dir string) {
	t.Helper()
	_, err := kirocli.ReadSessionRecord(t.Context(), dir)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadSessionRecord = %v, want a refusal that is not fs.ErrNotExist", err)
	}
	if strings.Contains(err.Error(), filepath.Clean(dir)) {
		t.Errorf("error %q holds the path", err)
	}
}

func TestReadSessionRecord_links(t *testing.T) {
	t.Run("refuses a link to a regular file", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		writeRecord(t, target, `{"id":"sess_abc"}`)
		if err := os.Symlink(filepath.Join(target, kirocli.SessionRecordName), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		refused(t, dir)
	})
	t.Run("refuses a link to nothing", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		refused(t, dir)
	})
	t.Run("refuses a linked session directory", func(t *testing.T) {
		target := t.TempDir()
		writeRecord(t, target, `{"id":"sess_abc"}`)
		dir := filepath.Join(t.TempDir(), "sess_abc")
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
		// The kernel follows a link before a trailing "/" or "/.", so each spelling must be refused too.
		for _, tc := range []struct{ name, suffix string }{
			{"bare", ""},
			{"trailing slash", "/"},
			{"trailing dot", "/."},
			{"trailing dot slash", "/./"},
		} {
			t.Run(tc.name, func(t *testing.T) { refused(t, dir+tc.suffix) })
		}
	})
}

func TestReadSessionRecord_refusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, kirocli.SessionRecordName), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	refused(t, dir)
}

func TestReadSessionRecord_refusesSocket(t *testing.T) {
	// A short directory keeps the socket path under the sun_path limit.
	dir, err := os.MkdirTemp("/tmp", "kc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, kirocli.SessionRecordName))
	if err != nil {
		t.Skipf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	refused(t, dir)
}
