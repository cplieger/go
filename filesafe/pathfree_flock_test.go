//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// noLinkDir is the os package's lock directory on a filesystem that refuses
// hard links, as some network and FUSE mounts do.
type noLinkDir struct{ osLockDir }

func (noLinkDir) Link(oldname, newname string) error {
	return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EOPNOTSUPP}
}

// A refused hard link while creating the lock file names the caller's lock
// file, never the staging name or the lock file's own path in the message.
func TestPathFree_LeaseCreateRefusedLink(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	a := leaseAttempt{dir: noLinkDir{}, base: path, name: path}
	f, _, err := a.create()
	if f != nil {
		_ = f.Close()
	}
	assertNamedCause(t, "leaseAttempt.create with a refused link", err, path, syscall.EOPNOTSUPP)
	if le, ok := errors.AsType[*os.LinkError](err); !ok || le.New != path {
		t.Errorf("leaseAttempt.create = %v, want the *os.LinkError for %s kept in the chain", err, path)
	}
}
