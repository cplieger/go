//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLease_ReachIsReadAtEachCall(t *testing.T) {
	withoutLists(t)
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	got, err := l.Reach()
	if err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	assertReach(t, got, nil)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err = l.Reach(); err != nil {
		t.Fatalf("Reach after chmod = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits | PrincipalOtherBits})
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err = l.Reach(); err != nil {
		t.Fatalf("Reach after the fix = %v, want nil", err)
	}
	assertReach(t, got, nil)
}

func TestLease_ReachAfterClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	reach, err := l.Reach()
	if !errors.Is(err, fs.ErrClosed) || reach != nil {
		t.Fatalf("Reach after Close = %v, %v, want nil, fs.ErrClosed", reach, err)
	}
	if strings.Contains(err.Error(), filepath.Dir(path)) {
		t.Errorf("Error() = %q, want no path", err)
	}
	if got, ok := FailedName(err); !ok || got != path {
		t.Errorf("FailedName = %q, %v, want %q, true", got, ok, path)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reached a path error naming %q, want a path-free cause", pe.Path)
	}
}

// Reach reads the locked file, not its name: with the lock file moved aside
// and another file at its name, Covers is false and Reach reports the held
// file's mode.
func TestLease_ReachReadsTheHeldFileNotTheName(t *testing.T) {
	withoutLists(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	aside := filepath.Join(dir, "aside.lock")
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if covers, err := l.Covers(); err != nil || covers {
		t.Fatalf("Covers = %v, %v, want false, nil", covers, err)
	}
	if err := os.Chmod(aside, 0o640); err != nil {
		t.Fatal(err)
	}
	got, err := l.Reach()
	if err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits})
}

func TestLease_ReachRefusesAnOwnerChange(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown to another user needs root")
	}
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	if err := os.Chown(path, int(strangerUID), int(strangerUID)); err != nil {
		t.Fatal(err)
	}
	if reach, err := l.Reach(); !errors.Is(err, ErrNotOwned) || reach != nil {
		t.Errorf("Reach after chown = %v, %v, want nil, ErrNotOwned", reach, err)
	}
}
