package kirocli_test

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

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
