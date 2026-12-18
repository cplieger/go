//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReachOf_ReportsAFileOrDirectory(t *testing.T) {
	withoutLists(t)
	dir := filepath.Join(t.TempDir(), "export")
	mkdirExact(t, dir, 0o750)
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	got, err := ReachOf(d)
	if err != nil {
		t.Fatalf("ReachOf(dir) = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachDir, Principals: PrincipalGroupBits})

	f, _ := openFileAt(t, 0o604)
	if got, err = ReachOf(f); err != nil {
		t.Fatalf("ReachOf(file) = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalOtherBits})
}

func TestReachOf_Refuses(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if reach, err := ReachOf(nil); !errors.Is(err, ErrUnsafePath) || reach != nil {
			t.Errorf("ReachOf(nil) = %v, %v, want nil, ErrUnsafePath", reach, err)
		}
	})
	t.Run("a FIFO", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "fifo")
		if err := MkfifoForTest(path); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if reach, err := ReachOf(f); !errors.Is(err, ErrNotRegular) || reach != nil {
			t.Errorf("ReachOf(fifo) = %v, %v, want nil, ErrNotRegular", reach, err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		f, path := openFileAt(t, 0o600)
		_ = f.Close()
		reach, err := ReachOf(f)
		if !errors.Is(err, fs.ErrClosed) || reach != nil {
			t.Fatalf("ReachOf(closed) = %v, %v, want nil, fs.ErrClosed", reach, err)
		}
		assertNamedCause(t, "ReachOf(closed)", err, path, fs.ErrClosed)
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != path {
			t.Errorf("ReachOf(closed) = %v, want the *fs.PathError naming the file it was opened as", err)
		}
	})
}

// A ReachOf refuses no owner: an object another user owns is reported, and
// the owner left out is the uid on the descriptor. Changing a file's owner
// needs root.
func TestReachOf_RefusesNoOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown to another user needs root")
	}
	withoutLists(t)
	f, path := openFileAt(t, 0o640)
	if err := os.Chown(path, int(strangerUID), int(strangerUID)); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckDataFile(f); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("CheckDataFile(foreign) = %v, want ErrNotOwned", err)
	}
	got, err := ReachOf(f)
	if err != nil {
		t.Fatalf("ReachOf(foreign) = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits})
}
