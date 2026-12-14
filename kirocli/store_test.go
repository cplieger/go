package kirocli_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	t.Run("counts an entry that is not a directory", func(t *testing.T) {
		store := t.TempDir()
		p := filepath.Join(mkdir(t, store, "bucket"), liveID)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := kirocli.SessionDirs(store, id)
		if err != nil || !slices.Equal(got, []string{p}) {
			t.Errorf("SessionDirs = %q, %v; want %q", got, err, []string{p})
		}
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
