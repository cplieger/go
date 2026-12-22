//go:build !windows

package filesafe

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEnsurePrivateDirInRoot_CreatesAndFindsAPrivateDirectory(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	for _, created := range []bool{true, false} {
		h := &captureHandler{}
		res, err := EnsurePrivateDirInRoot(root, "keys", WithLogger(slog.New(h)))
		if err != nil || res.Created != created || res.Mode != privateDirMode {
			t.Fatalf("EnsurePrivateDirInRoot = (%+v, %v), want Created %v at 0700", res, err, created)
		}
		assertReach(t, res.Reach, nil)
		assertOnlyReachWarn(t, h, warnPrivateDir, res.Reach)
	}
	assertDirMode(t, filepath.Join(dir, "keys"), privateDirMode)
}

// A found directory's reach is the rooted data check's, returned and warned
// once, and "." judges the root itself with no create and, even under
// WithRepairOwnedDir, no chmod.
func TestEnsurePrivateDirInRoot_ReportsTheDataCheckReach(t *testing.T) {
	for name, opts := range map[string][]PrivateDirOption{"wide": nil, ".": nil, ". under repair": {WithRepairOwnedDir(true)}} {
		t.Run(name, func(t *testing.T) {
			name := strings.TrimSuffix(name, " under repair")
			root, dir := openPrivateTestRoot(t)
			path := filepath.Join(dir, name)
			if name == "." {
				if err := os.Chmod(dir, 0o750); err != nil {
					t.Fatal(err)
				}
			} else {
				mkdirExact(t, path, 0o750)
			}
			want, err := CheckDataDirInRoot(root, name)
			if err != nil || want == nil {
				t.Fatalf("CheckDataDirInRoot = (%v, %v), want a reach", want, err)
			}
			h := &captureHandler{}
			res, err := EnsurePrivateDirInRoot(root, name, append(opts, WithLogger(slog.New(h)))...)
			if err != nil || res.Created || res.Repaired || !sameReach(res.Reach, want) {
				t.Errorf("EnsurePrivateDirInRoot(%s) = (%+v, %v), want found, unrepaired, with Reach %v", name, res, err, want)
			}
			assertOnlyReachWarn(t, h, warnPrivateDir, want)
			if got := permOf(t, path); got != 0o750 {
				t.Errorf("mode = %#o, want 0750 unchanged", got)
			}
		})
	}
}

func TestEnsurePrivateDirInRoot_RefusesWrongFiles(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mkdirExact(t, filepath.Join(dir, "real"), 0o700)
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]error{"f": ErrNotDirectory, "link": ErrSymlinkTarget, "../out": ErrUnsafePath, "": ErrEmptyPath} {
		if _, err := EnsurePrivateDirInRoot(root, name); !errors.Is(err, want) {
			t.Errorf("EnsurePrivateDirInRoot(%q) = %v, want %v", name, err, want)
		}
	}
	if _, err := EnsurePrivateDirInRoot(nil, "keys"); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("EnsurePrivateDirInRoot(nil root) = %v, want ErrUnsafePath", err)
	}
}

// WithOwner is refused before anything is created wherever it cannot apply.
func TestWithOwner_RefusedWhereItCannotApply(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "a"), 0o700)
	ok := DirOwner{UID: 1, GID: 1}
	for name, call := range map[string]func() error{
		"EnsurePrivateDir": func() error {
			_, err := EnsurePrivateDir(filepath.Join(dir, "abs"), WithOwner(ok))
			return err
		},
		"a nested name":   func() error { _, err := EnsurePrivateDirInRoot(root, "a/b", WithOwner(ok)); return err },
		"the root itself": func() error { _, err := EnsurePrivateDirInRoot(root, ".", WithOwner(ok)); return err },
		"a negative uid": func() error {
			_, err := EnsurePrivateDirInRoot(root, "neg", WithOwner(DirOwner{UID: -1, GID: 1}))
			return err
		},
		"a negative gid": func() error {
			_, err := EnsurePrivateDirInRoot(root, "neggid", WithOwner(DirOwner{UID: 1, GID: -1}))
			return err
		},
		"a uid past uint32": func() error {
			_, err := EnsurePrivateDirInRoot(root, "biguid", WithOwner(DirOwner{UID: pastOwnerID(), GID: 1}))
			return err
		},
		"a gid past uint32": func() error {
			_, err := EnsurePrivateDirInRoot(root, "big", WithOwner(DirOwner{UID: 1, GID: pastOwnerID()}))
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: err = %v, want ErrInvalidArgument", name, err)
		}
	}
	for _, name := range []string{"abs", "a/b", "neg", "neggid", "biguid", "big"} {
		assertNotExist(t, filepath.Join(dir, name))
	}
}

// pastOwnerID is an id chown(2) cannot take: the all-ones uint32 where int
// holds it, and a negative int where it is 32 bits.
func pastOwnerID() int {
	id := int64(maxOwnerID) + 1
	return int(id)
}

// As root, WithOwner creates the directory owner-only for the given owner and
// reads the owner back; a found directory must already be that owner's and is
// never chowned.
func TestWithOwner_CreatesForTheOwnerAndJudgesAFoundOne(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs CAP_CHOWN to give a directory another owner")
	}
	root, dir := openPrivateTestRoot(t)
	owner := DirOwner{UID: 4242, GID: 4343}
	res, err := EnsurePrivateDirInRoot(root, "drs", WithOwner(owner))
	if err != nil || !res.Created || res.Mode != privateDirMode {
		t.Fatalf("EnsurePrivateDirInRoot(WithOwner) = (%+v, %v), want created at 0700", res, err)
	}
	assertReach(t, res.Reach, nil)
	var st syscall.Stat_t
	if err := syscall.Lstat(filepath.Join(dir, "drs"), &st); err != nil || st.Uid != 4242 || st.Gid != 4343 {
		t.Fatalf("Lstat = (uid %d, gid %d, %v), want 4242:4343", st.Uid, st.Gid, err)
	}
	if res, err := EnsurePrivateDirInRoot(root, "drs", WithOwner(owner)); err != nil || res.Created {
		t.Errorf("EnsurePrivateDirInRoot(found, the owner's) = (%+v, %v), want found", res, err)
	}
	// A found directory is judged by its uid alone and never chowned.
	mkdirExact(t, filepath.Join(dir, "othergid"), 0o700)
	if err := os.Chown(filepath.Join(dir, "othergid"), owner.UID, 0); err != nil {
		t.Fatal(err)
	}
	if res, err := EnsurePrivateDirInRoot(root, "othergid", WithOwner(owner)); err != nil || res.Created {
		t.Errorf("EnsurePrivateDirInRoot(found, the owner's uid, another gid) = (%+v, %v), want found", res, err)
	}
	if err := syscall.Lstat(filepath.Join(dir, "othergid"), &st); err != nil || st.Uid != 4242 || st.Gid != 0 {
		t.Errorf("Lstat(othergid) = (uid %d, gid %d, %v), want 4242:0 unchanged", st.Uid, st.Gid, err)
	}

	mkdirExact(t, filepath.Join(dir, "mine"), 0o700)
	_, err = EnsurePrivateDirInRoot(root, "mine", WithOwner(owner))
	no, isNotOwned := errors.AsType[*NotOwnedError](err)
	if !isNotOwned || no.Owner != 0 || no.ExpectedUID != 4242 || no.EUID != 0 {
		t.Fatalf("EnsurePrivateDirInRoot(found, another owner's) = %v, want a *NotOwnedError {Owner 0, ExpectedUID 4242, EUID 0}", err)
	}
	if want := "filesafe: not owned by the expected uid: owned by uid 0, want uid 4242; its owner could replace the checked path"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if err := syscall.Lstat(filepath.Join(dir, "mine"), &st); err != nil || st.Uid != 0 {
		t.Errorf("Lstat(mine) = (uid %d, %v), want it never chowned", st.Uid, err)
	}
}

// A chown the process may not make fails the call and removes the directory
// it created, so a retry is not refused as another owner's.
func TestWithOwner_AFailedChownRemovesTheCreatedDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may chown; the refusal needs an unprivileged uid")
	}
	root, dir := openPrivateTestRoot(t)
	_, err := EnsurePrivateDirInRoot(root, "drs", WithOwner(DirOwner{UID: os.Geteuid() + 1, GID: os.Getegid()}))
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("EnsurePrivateDirInRoot(WithOwner, unprivileged) = %v, want EPERM", err)
	}
	assertNotExist(t, filepath.Join(dir, "drs"))
}
