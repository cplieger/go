//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package filesafe

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A refused hard link while creating the lock file, as a filesystem without
// hard links gives, names the caller's lock file, never the staging name or
// the lock file's own path in the message. Serial: linkLockFile is package
// state.
func TestPathFree_LeaseCreateRefusedLink(t *testing.T) {
	orig := linkLockFile
	t.Cleanup(func() { linkLockFile = orig })
	linkLockFile = func(_ *os.Root, oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EOPNOTSUPP}
	}
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	l, err := TryLease(path)
	if l != nil {
		_ = l.Close()
	}
	assertNamedCause(t, "TryLease with a refused link", err, path, syscall.EOPNOTSUPP)
	assertNoPathCause(t, "TryLease with a refused link", err)
}
