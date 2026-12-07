package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenParentInRoot_AliasToTheRenamedComponentIsRefused is the window an
// identity check cannot close while pinning an ancestor: the component is
// renamed aside and a link to its new name is left at the old one, so the
// directory the open reaches is the very inode the Lstat inspected and every
// comparison passes. Only an open of that one component on the parent's own
// descriptor, with O_NOFOLLOW, refuses it.
func TestOpenParentInRoot_AliasToTheRenamedComponentIsRefused(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "inner"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	withPinOpenHook(t, once(func() {
		if rnErr := os.Rename(sub, filepath.Join(dir, "saved")); rnErr != nil {
			t.Errorf("rename the component aside: %v", rnErr)
		}
		if lnErr := os.Symlink("saved", sub); lnErr != nil {
			t.Errorf("leave a link to it at the component: %v", lnErr)
		}
	}))

	parent, base, err := OpenParentInRoot(root, "sub/inner/data.bin")
	if err == nil {
		_ = parent.Close()
		t.Fatalf("OpenParentInRoot over an alias to the renamed component = nil (base %q), want a refusal", base)
	}
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("err = %v, want ErrSymlinkTarget: a link is at the component now", err)
	}
	if !errors.Is(err, ErrRaced) {
		t.Errorf("err = %v, want ErrRaced too: the link replaced a directory, so a retry can cure it", err)
	}
	if name, found := FailedName(err); !found || name != "sub" {
		t.Errorf("FailedName = (%q, %v), want (\"sub\", true)", name, found)
	}
}

// withPinConfirmedHook installs fn between a component's no-follow confirm
// and the OpenRoot that follows it, for one test. Serial (no t.Parallel): the
// hook is package state.
func withPinConfirmedHook(t *testing.T, fn func(name string)) {
	t.Helper()
	pinConfirmedHook = fn
	t.Cleanup(func() { pinConfirmedHook = nil })
}

// TestOpenParentInRoot_AliasPlantedAfterTheNoFollowConfirmIsRefused is the
// second half of the same window: the no-follow open of one component proves
// what the name denoted, and OpenRoot then resolves that name again, so an
// alias planted in between is followed and reaches the inode the no-follow
// open had confirmed. The pin is returned only while the name still denotes
// that directory itself, which the re-read of the entry decides.
func TestOpenParentInRoot_AliasPlantedAfterTheNoFollowConfirmIsRefused(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "inner"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	withPinConfirmedHook(t, once(func() {
		if rnErr := os.Rename(sub, filepath.Join(dir, "saved")); rnErr != nil {
			t.Errorf("rename the component aside: %v", rnErr)
		}
		if lnErr := os.Symlink("saved", sub); lnErr != nil {
			t.Errorf("leave a link to it at the component: %v", lnErr)
		}
	}))

	parent, base, err := OpenParentInRoot(root, "sub/inner/data.bin")
	if err == nil {
		_ = parent.Close()
		t.Fatalf("OpenParentInRoot over an alias planted after the confirm = nil (base %q), want a refusal", base)
	}
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("err = %v, want ErrSymlinkTarget: a link is at the component now", err)
	}
	if !errors.Is(err, ErrRaced) {
		t.Errorf("err = %v, want ErrRaced too: the link replaced a directory, so a retry can cure it", err)
	}
	if name, found := FailedName(err); !found || name != "sub" {
		t.Errorf("FailedName = (%q, %v), want (\"sub\", true)", name, found)
	}
}
