package ownersock

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

func TestClose_removesItsOwnSocket(t *testing.T) {
	t.Parallel()
	_, path := sockPaths(t)
	ln := listens(t, path, nil)
	if err := ln.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket after Close: %v, want it gone", err)
	}
	dials(t, listensAgain(t, path))
}

// listensAgain starts another server at path and returns path.
func listensAgain(t *testing.T, path string) string {
	t.Helper()
	listens(t, path, nil)
	return path
}

// A server that ends late leaves the socket of the one that took its place.
func TestClose_leavesTheSocketOfAnother(t *testing.T) {
	t.Parallel()
	_, path := sockPaths(t)
	first := listens(t, path, nil)
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	listens(t, path, nil)
	if err := os.Chtimes(path, time.Time{}, fi.ModTime()); err != nil { // so that only the file differs
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	dials(t, path)
}

// A new socket can get the inode number of the one before it.
func TestClose_leavesASocketWithItsInodeNumber(t *testing.T) {
	t.Parallel()
	_, path := sockPaths(t)
	ln := listens(t, path, nil)
	if err := os.Chtimes(path, time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the socket of another time after Close: %v, want it left", err)
	}
}

// A Close that cannot have the lease does not wait for it and leaves the socket, which
// the next start replaces.
func TestClose_whileAnotherStartHoldsTheLease(t *testing.T) {
	t.Parallel()
	_, path := sockPaths(t)
	ln := listens(t, path, nil)
	lease, err := filesafe.TryLease(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the socket after Close: %v, want it left behind", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	dials(t, listensAgain(t, path))
}
