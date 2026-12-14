//go:build unix

package kirocli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func TestSessionDirs_skipsLinkedBucket(t *testing.T) {
	store := t.TempDir()
	elsewhere := mkdir(t, t.TempDir(), "bucket")
	mkdir(t, elsewhere, liveID)
	if err := os.Symlink(elsewhere, filepath.Join(store, "linked")); err != nil {
		t.Fatal(err)
	}
	got, err := kirocli.SessionDirs(store, mustID(t, liveID))
	if err != nil || len(got) != 0 {
		t.Errorf("SessionDirs = %q, %v; want none", got, err)
	}
}
