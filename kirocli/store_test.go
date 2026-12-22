package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/go/kirocli"
)

const liveID = "sess_b59b9882-2f77-43ce-b0bd-593fd6e50309"

func mustID(t *testing.T, s string) kirocli.SessionID {
	t.Helper()
	id, err := kirocli.ParseSessionID(s)
	if err != nil {
		t.Fatalf("ParseSessionID(%q): %v", s, err)
	}
	return id
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// requireDoubt checks that SessionDirs returns an error naming neither the store nor the id, and no list.
func requireDoubt(t *testing.T, store string, id kirocli.SessionID) error {
	t.Helper()
	got, err := kirocli.SessionDirs(store, id)
	if err == nil || got != nil {
		t.Fatalf("SessionDirs = %q, %v; want an error and no list", got, err)
	}
	if msg := err.Error(); strings.Contains(msg, store) || strings.Contains(msg, id.String()) {
		t.Errorf("error %q holds the path or the id", msg)
	}
	return err
}

func TestSessionDir(t *testing.T) {
	t.Run("joins the id below the bucket", func(t *testing.T) {
		bucket := filepath.Join("home", ".kiro", kirocli.SessionsDirName, "1eb541da4f91b9f3")
		got, err := kirocli.SessionDir(bucket, mustID(t, liveID))
		if err != nil || got != filepath.Join(bucket, liveID) {
			t.Errorf("SessionDir = %q, %v; want %q", got, err, filepath.Join(bucket, liveID))
		}
	})
	t.Run("refuses the zero id", func(t *testing.T) {
		got, err := kirocli.SessionDir("bucket", kirocli.SessionID{})
		if err == nil {
			t.Errorf("SessionDir(zero) = %q, want an error", got)
		}
	})
}

func TestSessionDirs(t *testing.T) {
	id := mustID(t, liveID)
	t.Run("finds the id in every bucket in name order", func(t *testing.T) {
		store := t.TempDir()
		b := mkdir(t, store, "b-bucket", liveID)
		a := mkdir(t, store, "a-bucket", liveID)
		mkdir(t, store, "c-bucket", "sess_other")
		got, err := kirocli.SessionDirs(store, id)
		if err != nil || !slices.Equal(got, []string{a, b}) {
			t.Errorf("SessionDirs = %q, %v; want %q", got, err, []string{a, b})
		}
	})
	t.Run("skips a bucket without the session", func(t *testing.T) {
		store := t.TempDir()
		mkdir(t, store, "bucket")
		got, err := kirocli.SessionDirs(store, id)
		if err != nil || got != nil {
			t.Errorf("SessionDirs = %q, %v; want none", got, err)
		}
	})
	t.Run("reports a file at the session path", func(t *testing.T) {
		store := t.TempDir()
		mkdir(t, store, "a-bucket", liveID)
		if err := os.WriteFile(filepath.Join(mkdir(t, store, "b-bucket"), liveID), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		requireDoubt(t, store, id)
	})
	t.Run("skips the cli directory and files in the store", func(t *testing.T) {
		store := t.TempDir()
		mkdir(t, store, kirocli.CLIDirName, liveID)
		if err := os.WriteFile(filepath.Join(store, "a-file"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := kirocli.SessionDirs(store, id)
		if err != nil || len(got) != 0 {
			t.Errorf("SessionDirs = %q, %v; want none", got, err)
		}
	})
	t.Run("refuses the zero id", func(t *testing.T) {
		got, err := kirocli.SessionDirs(t.TempDir(), kirocli.SessionID{})
		if err == nil {
			t.Errorf("SessionDirs(zero) = %q, want an error", got)
		}
	})
	t.Run("a missing store matches fs.ErrNotExist and names no path", func(t *testing.T) {
		store := filepath.Join(t.TempDir(), "absent-store")
		_, err := kirocli.SessionDirs(store, id)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("SessionDirs(missing) = %v, want fs.ErrNotExist", err)
		}
		if strings.Contains(err.Error(), "absent-store") {
			t.Errorf("error %q holds the path", err)
		}
	})
}

// The store and bucket fit Linux's 4096-byte PATH_MAX and the session path does not, so Lstat fails as root too.
func TestSessionDirs_reportsLstatFailure(t *testing.T) {
	const storeLen = 3860
	store := t.TempDir()
	for n := storeLen - len(store) - 1; n > 0; n = storeLen - len(store) - 1 {
		store = filepath.Join(store, strings.Repeat("d", min(n, 200)))
	}
	mkdir(t, store, strings.Repeat("b", 200))
	if err := requireDoubt(t, store, mustID(t, liveID)); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Errorf("SessionDirs(long path) = %v, want ENAMETOOLONG", err)
	}
}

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
