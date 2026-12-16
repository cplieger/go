//go:build !windows

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// openFileAt creates a file, opens it read-only and then sets mode exactly,
// so a mode without the owner's read bit still yields a descriptor when the
// test runs unprivileged.
func openFileAt(t *testing.T, mode os.FileMode) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return f, path
}

func TestCheckPrivateFile_AcceptsOwnerOnlyModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400, 0o200} {
		f, _ := openFileAt(t, mode)
		if err := CheckPrivateFile(f); err != nil {
			t.Errorf("CheckPrivateFile(%#o) = %v, want nil", mode, err)
		}
	}
}

func TestCheckPrivateFile_RefusesAnyBitBeyond0600(t *testing.T) {
	for _, tc := range []struct {
		octal string
		mode  os.FileMode
	}{
		{"0640", 0o640},
		{"0700", 0o700},
		{"0601", 0o601},
		{"04600", os.ModeSetuid | 0o600},
		{"02600", os.ModeSetgid | 0o600},
		{"01600", os.ModeSticky | 0o600},
	} {
		t.Run(tc.octal, func(t *testing.T) {
			f, path := openFileAt(t, tc.mode)
			err := CheckPrivateFile(f)
			if want := "(mode " + tc.octal + ")"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want a message containing %q", err, want)
			}
			assertModeTooOpen(t, err, path, path, tc.mode)
			if mt, _ := errors.AsType[*ModeTooOpenError](err); mt != nil && mt.Principals != 0 {
				t.Errorf("Principals = %v, want none: the mode decided", mt.Principals)
			}
		})
	}
}

func TestCheckPrivateFile_RefusesWhatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := CheckPrivateFile(d); !errors.Is(err, ErrNotRegular) {
		t.Errorf("CheckPrivateFile(directory) = %v, want ErrNotRegular", err)
	}

	fifo := filepath.Join(dir, "p")
	if err := MkfifoForTest(fifo); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	p, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := CheckPrivateFile(p); !errors.Is(err, ErrNotRegular) {
		t.Errorf("CheckPrivateFile(fifo) = %v, want ErrNotRegular", err)
	}
}

func TestCheckPrivateFile_RefusesANilFile(t *testing.T) {
	if err := CheckPrivateFile(nil); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("CheckPrivateFile(nil) = %v, want ErrUnsafePath", err)
	}
}

func TestCheckPrivateFile_RefusesAClosedFile(t *testing.T) {
	f, path := openFileAt(t, 0o600)
	_ = f.Close()
	err := CheckPrivateFile(f)
	if err == nil {
		t.Fatal("CheckPrivateFile(closed) = nil, want an error")
	}
	if strings.Contains(err.Error(), path) {
		t.Errorf("Error() = %q holds the path", err)
	}
	if name, ok := FailedName(err); !ok || name != path {
		t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, path)
	}
}

func TestCheckPrivateFile_RefusesAnotherOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown to another uid needs root")
	}
	f, path := openFileAt(t, 0o600)
	if err := os.Chown(path, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	err := CheckPrivateFile(f)
	if !errors.Is(err, ErrNotOwned) {
		t.Fatalf("CheckPrivateFile(nobody's file) = %v, want ErrNotOwned", err)
	}
	if strings.Contains(err.Error(), path) {
		t.Errorf("Error() = %q holds the path", err)
	}
}
