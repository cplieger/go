//go:build unix

package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionDirs_reportsLinkedBucket(t *testing.T) {
	store := t.TempDir()
	elsewhere := mkdir(t, t.TempDir(), "bucket")
	if err := os.Symlink(elsewhere, filepath.Join(store, "linked")); err != nil {
		t.Fatal(err)
	}
	requireDoubt(t, store, mustID(t, liveID))
}

func TestSessionDirs_reportsLinkedSessionDir(t *testing.T) {
	store := t.TempDir()
	target := mkdir(t, t.TempDir(), liveID)
	if err := os.Symlink(target, filepath.Join(mkdir(t, store, "bucket"), liveID)); err != nil {
		t.Fatal(err)
	}
	if err := requireDoubt(t, store, mustID(t, liveID)); !strings.Contains(err.Error(), "link") {
		t.Errorf("SessionDirs(linked session) = %v, want a link error", err)
	}
}

func TestSessionDirs_reportsLinkLoop(t *testing.T) {
	store := t.TempDir()
	loop := filepath.Join(mkdir(t, store, "bucket"), liveID)
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if err := requireDoubt(t, store, mustID(t, liveID)); !strings.Contains(err.Error(), "link") {
		t.Errorf("SessionDirs(link loop) = %v, want a link error", err)
	}
}

func TestSessionDirs_reportsUnreadableBucket(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 directory")
	}
	store := t.TempDir()
	bucket := mkdir(t, store, "bucket")
	mkdir(t, bucket, liveID)
	if err := os.Chmod(bucket, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bucket, 0o755) })
	if err := requireDoubt(t, store, mustID(t, liveID)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("SessionDirs(unreadable) = %v, want fs.ErrPermission", err)
	}
}
