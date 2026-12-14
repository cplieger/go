//go:build unix

package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func TestReadSessionRecord_links(t *testing.T) {
	t.Run("follows a link to a regular file", func(t *testing.T) {
		dir, target := t.TempDir(), t.TempDir()
		writeRecord(t, target, `{"id":"sess_abc"}`)
		if err := os.Symlink(filepath.Join(target, kirocli.SessionRecordName), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		rec, err := kirocli.ReadSessionRecord(dir)
		if err != nil || rec.ID.String() != "sess_abc" {
			t.Errorf("ReadSessionRecord(link) = %q, %v; want sess_abc", rec.ID, err)
		}
	})
	t.Run("a link to nothing does not match fs.ErrNotExist", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, kirocli.SessionRecordName)); err != nil {
			t.Fatal(err)
		}
		_, err := kirocli.ReadSessionRecord(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadSessionRecord(dangling) = %v, want an error that is not fs.ErrNotExist", err)
		}
	})
}

func TestReadSessionRecord_refusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, kirocli.SessionRecordName), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	_, err := kirocli.ReadSessionRecord(dir)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadSessionRecord(fifo) = %v, want a not-regular error", err)
	}
}
