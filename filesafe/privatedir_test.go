package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestEnsurePrivateDirRepairsWidenedCreate pins that a directory this call
// created, whose mode came back WIDER than 0700, is repaired and re-verified
// rather than returned as compliant, with its reach as its one warning.
//
// Linux only: a new directory inherits its parent's S_ISGID there (mkdir(2),
// fs/inode.c inode_init_owner), and macOS and the BSDs never set it on mkdir.
// The fixture is verified before the assertion, so a kernel that stops
// widening fails the test as INVALID rather than passing vacuously.
func TestEnsurePrivateDirRepairsWidenedCreate(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "parent")
	mkdirExact(t, parent, os.ModeSetgid|privateDirMode)

	// Confirm the fixture still produces a mode mkdir did not ask for.
	witness := filepath.Join(parent, "witness")
	if err := os.Mkdir(witness, privateDirMode); err != nil {
		t.Fatalf("mkdir witness: %v", err)
	}
	widened := permOf(t, witness)
	if widened == privateDirMode {
		t.Fatalf("fixture no longer widens: a 0700 mkdir under a %v parent stored %#o, so this test cannot exercise the repair",
			os.ModeSetgid|privateDirMode, widened)
	}

	h := &captureHandler{}
	dir := filepath.Join(parent, "state")
	pd, err := EnsurePrivateDir(dir, WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("EnsurePrivateDir(%s) = %v, want nil", dir, err)
	}
	if !pd.Created {
		t.Fatal("Created = false, want true")
	}
	if !pd.Repaired {
		t.Errorf("Repaired = false, want true: mkdir stored %#o instead of %#o", widened, privateDirMode)
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o: the repair must re-stat, not report what was asked for", pd.Mode, privateDirMode)
	}
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o: the widening survived the repair", onDisk, privateDirMode)
	}
	assertOnlyReachWarn(t, h, warnPrivateDir, pd.Reach)
}

// permOf returns the bits chmod(2) owns for path, read with Lstat so a
// planted symlink is reported as itself, not its target.
func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return chmodBits(fi.Mode())
}

// mkdirExact creates dir and then CHMODs it to mode, because mkdir(2)'s
// mode is only a request (measured on ZFS nfs4acl: 0o700 mkdir stores
// 0770), and a fixture built from the mkdir mode alone would assert
// against whatever the filesystem happened to store.
func mkdirExact(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(dir, mode); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatalf("chmod %s to %#o: %v", dir, mode, err)
	}
	if got := permOf(t, dir); got != mode {
		t.Fatalf("fixture %s is mode %#o, want %#o: the filesystem refuses the mode this case needs", dir, got, mode)
	}
}

// mkdirStoresRequestedMode measures (rather than assumes) whether this
// filesystem honours a 0700 mkdir — the oracle the create-path tests need,
// since asserting either outcome unconditionally passes on one host and
// fails on the other for the right reason.
func mkdirStoresRequestedMode(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "_mode-oracle")
	if err := os.Mkdir(probe, privateDirMode); err != nil {
		t.Fatalf("mkdir oracle %s: %v", probe, err)
	}
	t.Cleanup(func() { _ = os.Remove(probe) })
	return permOf(t, probe) == privateDirMode
}

// TestEnforceModeStoresAndReportsTheMode pins that it reports the mode
// read back from the handle AFTER the chmod, not the mode asked for, in
// both a tightening and a widening direction.
func TestEnforceModeStoresAndReportsTheMode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()

	for _, want := range []os.FileMode{0o600, 0o640, 0o400} {
		got, err := EnforceMode(f, want)
		if err != nil {
			t.Fatalf("EnforceMode(f, %#o) = %v, want nil", want, err)
		}
		if got != want {
			t.Errorf("EnforceMode(f, %#o) = %#o, want %#o", want, got, want)
		}
		if onDisk := permOf(t, path); onDisk != want {
			t.Errorf("after EnforceMode(f, %#o) the file is %#o on disk, want %#o", want, onDisk, want)
		}
	}
}

// TestEnforceModeWorksOnADirectoryHandle pins that a directory's type
// bits never read as a mismatch: comparing the raw os.FileMode would see
// ModeDir|0700 against 0700 and refuse a directory it just set correctly.
func TestEnforceModeWorksOnADirectoryHandle(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "d")
	mkdirExact(t, dir, 0o777)
	f, err := os.Open(dir)
	if err != nil {
		t.Fatalf("open dir: %v", err)
	}
	defer f.Close()

	got, err := EnforceMode(f, privateDirMode)
	if err != nil {
		t.Fatalf("EnforceMode(dir, 0700) = %v, want nil", err)
	}
	if got != privateDirMode {
		t.Errorf("EnforceMode(dir, 0700) = %#o, want %#o (type bits must not be part of the comparison)", got, privateDirMode)
	}
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o", onDisk, privateDirMode)
	}
}

// TestEnforceModeNilFile pins that a nil file is a refusal, not a nil
// dereference.
func TestEnforceModeNilFile(t *testing.T) {
	t.Parallel()
	if _, err := EnforceMode(nil, privateDirMode); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("EnforceMode(nil, 0700) = %v, want ErrUnsafePath", err)
	}
}

// A closed descriptor fails fchmod first, so EnforceMode returns that error
// and stores nothing. An fstat failing after a successful fchmod on the same
// descriptor is not stageable without an injection seam.
func TestEnforceModeClosedFileReturnsItsError(t *testing.T) {
	t.Parallel()
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := EnforceMode(f, 0o600)
	if !errors.Is(err, os.ErrClosed) {
		t.Errorf("EnforceMode(closed file, 0600) error = %v, want os.ErrClosed", err)
	}
	if got != 0 {
		t.Errorf("EnforceMode(closed file, 0600) = %#o, want 0", got)
	}
}

// TestEnsurePrivateDirCreatesWhenAbsent pins the ordinary path: the level
// did not exist, this call made it, and what is on disk afterwards is
// owner-only regardless of the filesystem's mkdir behavior.
func TestEnsurePrivateDirCreatesWhenAbsent(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	honest := mkdirStoresRequestedMode(t, parent)
	dir := filepath.Join(parent, "state")

	pd, err := EnsurePrivateDir(dir)
	if err != nil {
		t.Fatalf("EnsurePrivateDir(%s) = %v, want nil", dir, err)
	}
	if !pd.Created {
		t.Error("Created = false, want true: the directory did not exist before the call")
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o", pd.Mode, privateDirMode)
	}
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o", onDisk, privateDirMode)
	}
	// Repaired describes the FILESYSTEM, so assert against what it was just
	// measured doing, not a guess.
	if wantRepaired := !honest; pd.Repaired != wantRepaired {
		t.Errorf("Repaired = %v, want %v (a 0700 mkdir in %s stores %#o)",
			pd.Repaired, wantRepaired, parent, permOf(t, dir))
	}
}

// TestEnsurePrivateDirAdoptsCompliantExisting pins the second-run case: a
// directory left behind by a previous boot is adopted, reported as
// not-created, and left exactly as found.
func TestEnsurePrivateDirAdoptsCompliantExisting(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "state")
	mkdirExact(t, dir, privateDirMode)

	pd, err := EnsurePrivateDir(dir)
	if err != nil {
		t.Fatalf("EnsurePrivateDir(pre-existing 0700) = %v, want nil", err)
	}
	if pd.Created {
		t.Error("Created = true, want false: the directory already existed")
	}
	if pd.Repaired {
		t.Error("Repaired = true, want false: a pre-existing directory is never chmod'ed")
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o", pd.Mode, privateDirMode)
	}
}

// TestEnsurePrivateDirRefusesPlantedOccupant pins the refusals that make
// this a custody check rather than a mkdir wrapper: each case is something
// a local user winning the name race could leave there.
//
// The FIFO case also has to RETURN: open(2) on a pipe with no writer
// blocks indefinitely, so a hang here is itself the finding.
func TestEnsurePrivateDirRefusesPlantedOccupant(t *testing.T) {
	t.Parallel()
	tests := []struct {
		plant func(t *testing.T, path string)
		name  string
		want  error
	}{
		{
			name: "symlink_to_a_compliant_directory",
			plant: func(t *testing.T, path string) {
				t.Helper()
				target := filepath.Join(filepath.Dir(path), "elsewhere")
				mkdirExact(t, target, privateDirMode)
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
			want: ErrSymlinkTarget,
		},
		{
			name: "dangling_symlink",
			plant: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Symlink(filepath.Join(filepath.Dir(path), "missing"), path); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
			want: ErrSymlinkTarget,
		},
		{
			name: "plain_file",
			plant: func(t *testing.T, path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
					t.Fatalf("write file: %v", err)
				}
			},
			want: ErrNotDirectory,
		},
		{
			name: "fifo",
			plant: func(t *testing.T, path string) {
				t.Helper()
				if err := MkfifoForTest(path); err != nil {
					t.Fatalf("mkfifo: %v", err)
				}
			},
			want: ErrNotDirectory,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "state")
			tt.plant(t, dir)

			pd, err := EnsurePrivateDir(dir)
			if !errors.Is(err, tt.want) {
				t.Errorf("EnsurePrivateDir(%s planted) = %v, want %v", tt.name, err, tt.want)
			}
			if pd != (PrivateDirResult{}) {
				t.Errorf("PrivateDirResult = %+v, want the zero value: a refusal reaches no verdict", pd)
			}
		})
	}
}

// TestEnsurePrivateDirReportsWideExistingMode pins that any group or other
// bit on a pre-existing directory is reported as the data check's reach,
// never refused, and the directory is left exactly as found: a wide mode on
// an owned directory can be deliberate.
func TestEnsurePrivateDirReportsWideExistingMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []os.FileMode{0o770, 0o750, 0o710, 0o707, 0o701, 0o704} {
		t.Run(mode.String(), func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "state")
			mkdirExact(t, dir, mode)
			want, err := CheckDataDir(dir)
			if err != nil || want == nil {
				t.Fatalf("CheckDataDir(%#o) = (%v, %v), want a reach", mode, want, err)
			}
			logger, logged := captureWarn()

			res, err := EnsurePrivateDir(dir, WithLogger(logger))
			if err != nil || !sameReach(res.Reach, want) || res.Mode != mode || res.Repaired {
				t.Errorf("EnsurePrivateDir(pre-existing %#o) = (%+v, %v), want Reach %v, the mode as found, unrepaired", mode, res, err, want)
			}
			if got := logged(); !strings.Contains(got, warnPrivateDir) || strings.Contains(got, dir) {
				t.Errorf("logged %q, want the reach warning and no path", got)
			}
			if got := permOf(t, dir); got != mode {
				t.Errorf("directory is now %#o, want it left at %#o without WithRepairOwnedDir", got, mode)
			}
		})
	}
}

// TestEnsurePrivateDirRefusesForeignOwner pins that a perfectly-moded
// 0700 directory owned by another uid is still refused: its owner could
// rename or replace it after the verdict returns.
//
// Needs privilege to chown a directory away, so it skips rather than
// faking the ownership under test.
func TestEnsurePrivateDirRefusesForeignOwner(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		t.Skip("needs privilege to create a directory owned by another uid")
	}
	dir := filepath.Join(t.TempDir(), "state")
	mkdirExact(t, dir, privateDirMode)
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatalf("chown: %v", err)
	}

	_, err := EnsurePrivateDir(dir)
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("EnsurePrivateDir(foreign-owned 0700) = %v, want ErrNotOwned", err)
	}
}

// TestEnsurePrivateDirRepairsACreateTheFilesystemWidened pins the same
// repair on every Unix: the hook stores 0770 between the mkdir and the open,
// the mode a 0700 mkdir stores on ZFS with nfs4acl, so the created directory
// must come back repaired and re-verified. Serial: the hook is package state.
func TestEnsurePrivateDirRepairsACreateTheFilesystemWidened(t *testing.T) {
	const widened os.FileMode = 0o770
	privateDirCreatedHook = func(dir string) {
		if err := os.Chmod(dir, widened); err != nil {
			t.Errorf("widen %s: %v", dir, err)
		}
	}
	t.Cleanup(func() { privateDirCreatedHook = nil })

	h := &captureHandler{}
	dir := filepath.Join(t.TempDir(), "state")
	pd, err := EnsurePrivateDir(dir, WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("EnsurePrivateDir(%s) = %v, want nil", dir, err)
	}
	if !pd.Created {
		t.Error("Created = false, want true: the directory did not exist before the call")
	}
	if !pd.Repaired {
		t.Errorf("Repaired = false, want true: the filesystem stored %#o instead of %#o", widened, privateDirMode)
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o: the repair must re-stat, not report what was asked for", pd.Mode, privateDirMode)
	}
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o: the widening survived the repair", onDisk, privateDirMode)
	}
	assertOnlyReachWarn(t, h, warnPrivateDir, pd.Reach)
}

// TestEnsurePrivateDirWarnsOnlyItsReach pins that a create logs no warning
// of its own beside its reach's.
func TestEnsurePrivateDirWarnsOnlyItsReach(t *testing.T) {
	t.Parallel()
	h := &captureHandler{}
	res, err := EnsurePrivateDir(filepath.Join(t.TempDir(), "state"), WithLogger(slog.New(h)))
	if err != nil {
		t.Fatalf("EnsurePrivateDir = %v, want nil", err)
	}
	assertOnlyReachWarn(t, h, warnPrivateDir, res.Reach)
}

// A chmod of a directory the call created that fails for a reason other than
// EPERM fails the call. Serial: enforceMode is package state.
func TestEnsurePrivateDir_AFailedCreateChmodFails(t *testing.T) {
	stubChmodErrno(t, syscall.EIO)
	if _, err := EnsurePrivateDir(filepath.Join(t.TempDir(), "keys")); !errors.Is(err, syscall.EIO) {
		t.Errorf("EnsurePrivateDir(chmod EIO) = %v, want EIO", err)
	}
}

// A repair of a found directory that the filesystem refuses fails the call:
// EPERM counts as a mode not stored only on an object the call created.
// Serial: enforceMode is package state.
func TestEnsurePrivateDir_ARefusedRepairFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "found")
	mkdirExact(t, dir, 0o750)
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, _ os.FileMode, _ string) (os.FileMode, error) {
		return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
	}
	if _, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true)); !errors.Is(err, syscall.EPERM) {
		t.Errorf("EnsurePrivateDir(found 0750, repair refused) = %v, want EPERM", err)
	}
	if got := permOf(t, dir); got != 0o750 {
		t.Errorf("mode = %#o, want 0750 unchanged", got)
	}
}

// TestEnsurePrivateDirRejectsBadPaths pins that the path gate fires
// before anything is created: a relative path would make the verdict a
// statement about the process's current directory.
func TestEnsurePrivateDirRejectsBadPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dir  string
		want error
	}{
		{"empty", "", ErrEmptyPath},
		{"relative", "state/dir", ErrUnsafePath},
		{"null_byte", "/tmp/a\x00b", ErrUnsafePath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := EnsurePrivateDir(tt.dir); !errors.Is(err, tt.want) {
				t.Errorf("EnsurePrivateDir(%q) = %v, want %v", tt.dir, err, tt.want)
			}
		})
	}
}

// TestEnsurePrivateDirDoesNotCreateParents pins the one-level contract:
// a missing ancestor is the caller's to establish. An os.MkdirAll here
// would create ancestors this function never inspected.
func TestEnsurePrivateDirDoesNotCreateParents(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "missing", "state")

	if _, err := EnsurePrivateDir(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("EnsurePrivateDir(%s) = %v, want an fs.ErrNotExist match", dir, err)
	}
	if _, err := os.Lstat(filepath.Join(base, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the missing parent exists after the call (lstat = %v); one level means one level", err)
	}
}

// TestEnsurePrivateDirLoopsForAMultiLevelPath pins that each level gets
// its own verdict, with the outer level established before the inner one
// is even named.
func TestEnsurePrivateDirLoopsForAMultiLevelPath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	outer := filepath.Join(base, "outer")
	inner := filepath.Join(outer, "inner")

	for _, dir := range []string{outer, inner} {
		pd, err := EnsurePrivateDir(dir)
		if err != nil {
			t.Fatalf("EnsurePrivateDir(%s) = %v, want nil", dir, err)
		}
		if !pd.Created {
			t.Errorf("%s: Created = false, want true", dir)
		}
		if got := permOf(t, dir); got != privateDirMode {
			t.Errorf("%s is %#o on disk, want %#o", dir, got, privateDirMode)
		}
	}
}

// TestEnsurePrivateDir_RepairOwnedDirAdoptsTheAppsOwnPastOutput pins the
// upgrade case: an app whose earlier release created a 0700 dir that
// stored 0770 meets its OWN directory on the next run, which the default
// leaves as it is.
func TestEnsurePrivateDir_RepairOwnedDirAdoptsTheAppsOwnPastOutput(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "legacy")
	mkdirExact(t, dir, 0o770)

	pd, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true))
	if err != nil {
		t.Fatalf("EnsurePrivateDir with WithRepairOwnedDir refused an owned 0770 dir: %v", err)
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o", pd.Mode, privateDirMode)
	}
	if !pd.Repaired {
		t.Error("Repaired = false; the option changed the mode, so the caller should be able to log the one-time repair")
	}
	if pd.Created {
		t.Error("Created = true for a pre-existing directory")
	}
	if got := permOf(t, dir); got != privateDirMode {
		t.Errorf("on-disk mode = %#o, want %#o", got, privateDirMode)
	}
}

// TestEnsurePrivateDir_LeavesAnOwnedWideDirWithoutTheOption pins that the
// default never narrows a directory somebody widened on purpose.
func TestEnsurePrivateDir_LeavesAnOwnedWideDirWithoutTheOption(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "shared")
	mkdirExact(t, dir, 0o750)

	res, err := EnsurePrivateDir(dir, WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil || res.Reach == nil || res.Repaired {
		t.Fatalf("EnsurePrivateDir = (%+v, %v), want a reach, unrepaired", res, err)
	}
	if got := permOf(t, dir); got != 0o750 {
		t.Errorf("mode changed to %#o without WithRepairOwnedDir", got)
	}
}

// TestEnsurePrivateDir_RepairOwnedDirStillRefusesAForeignOwner pins that
// the option relaxes exactly one refusal: the euid check must still fire
// first, or the option would let the library chmod a neighbour's
// directory.
func TestEnsurePrivateDir_RepairOwnedDirStillRefusesAForeignOwner(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		t.Skip("cannot chown to another uid unprivileged")
	}
	dir := filepath.Join(t.TempDir(), "theirs")
	mkdirExact(t, dir, 0o770)
	if err := os.Chown(dir, 12345, 12345); err != nil {
		t.Skipf("chown unavailable: %v", err)
	}

	if _, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true)); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("err = %v, want ErrNotOwned even with WithRepairOwnedDir", err)
	}
}

// TestEnsurePrivateDir_RepairOwnedDirLeavesAnAlreadyPrivateDirAlone pins
// that the option is not a blanket chmod: an already-private directory is
// adopted untouched and reports no repair.
func TestEnsurePrivateDir_RepairOwnedDirLeavesAnAlreadyPrivateDirAlone(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "fine")
	mkdirExact(t, dir, 0o700)

	pd, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true))
	if err != nil {
		t.Fatalf("EnsurePrivateDir: %v", err)
	}
	if pd.Repaired {
		t.Error("Repaired = true for a directory that was already 0700")
	}
	if pd.Mode != privateDirMode {
		t.Errorf("Mode = %#o, want %#o", pd.Mode, privateDirMode)
	}
}

// TestEnsurePrivateDirRefusesAPlantedSocket pins ErrNotDirectory for a Unix
// socket at the name (docs/durability.md), the occupant whose O_DIRECTORY
// open answers ENOTDIR on Linux and macOS but EOPNOTSUPP on OpenBSD, NetBSD
// and DragonFly, which test the socket type first.
func TestEnsurePrivateDirRefusesAPlantedSocket(t *testing.T) {
	t.Parallel()
	_, parent := shortTestRoot(t)
	dir := filepath.Join(parent, "s")
	listenUnixForTest(t, dir)

	pd, err := EnsurePrivateDir(dir)
	if !errors.Is(err, ErrNotDirectory) {
		t.Errorf("EnsurePrivateDir(socket planted) = %v, want ErrNotDirectory", err)
	}
	if pd != (PrivateDirResult{}) {
		t.Errorf("PrivateDirResult = %+v, want the zero value: a refusal reaches no verdict", pd)
	}
}

// TestOccupantRefusal_TheOccupantDecides pins that a refused open is named
// by what lstat finds at the name, whatever errno the kernel picked: a final
// symlink under O_NOFOLLOW is ELOOP on Linux and macOS, EMLINK on FreeBSD
// and DragonFly (open(2)), and a socket under O_DIRECTORY is ENOTDIR on
// Linux but EOPNOTSUPP on OpenBSD and NetBSD (their vfs_vnops.c). A
// directory at the name, or a failed lstat, leaves the open's error as it is.
func TestOccupantRefusal_TheOccupantDecides(t *testing.T) {
	t.Parallel()
	occ := lstatOccupants(t)
	gone := func() (os.FileInfo, error) { return nil, fs.ErrNotExist }
	for name, tc := range map[string]struct {
		errno syscall.Errno
		lstat func() (os.FileInfo, error)
		want  error
	}{
		"ENOTDIR on a file":       {syscall.ENOTDIR, found(occ.regular), ErrNotDirectory},
		"ENOTDIR on a symlink":    {syscall.ENOTDIR, found(occ.symlink), ErrSymlinkTarget},
		"ELOOP on a symlink":      {syscall.ELOOP, found(occ.symlink), ErrSymlinkTarget},
		"EMLINK on a symlink":     {syscall.EMLINK, found(occ.symlink), ErrSymlinkTarget},
		"EOPNOTSUPP on a socket":  {syscall.EOPNOTSUPP, found(occ.socket), ErrNotDirectory},
		"ENOTDIR on a socket":     {syscall.ENOTDIR, found(occ.socket), ErrNotDirectory},
		"EACCES on a directory":   {syscall.EACCES, found(occ.dir), nil},
		"ENOENT, name gone":       {syscall.ENOENT, gone, nil},
		"EOPNOTSUPP, lstat fails": {syscall.EOPNOTSUPP, gone, nil},
		"ENOTDIR, lstat fails":    {syscall.ENOTDIR, gone, nil},
	} {
		openErr := &fs.PathError{Op: "open", Path: "x", Err: tc.errno}
		got := occupantRefusal(openErr, "x", tc.lstat)
		if tc.want == nil {
			if got != openErr { //nolint:errorlint // identity: the same error comes back
				t.Errorf("%s: occupantRefusal = %v, want the open's error unchanged", name, got)
			}
			continue
		}
		if !errors.Is(got, tc.want) || !errors.Is(got, tc.errno) {
			t.Errorf("%s: occupantRefusal = %v, want %v wrapping %v", name, got, tc.want, tc.errno)
		}
	}
}

// assertNotDirectory requires err to be a *NotDirectoryError naming name with
// a mode of kind wantType.
func assertNotDirectory(t *testing.T, err error, name string, wantType os.FileMode) {
	t.Helper()
	if !errors.Is(err, ErrNotDirectory) {
		t.Errorf("err = %v, want it to match ErrNotDirectory", err)
	}
	nd, ok := errors.AsType[*NotDirectoryError](err)
	if !ok {
		t.Fatalf("err = %v, want a *NotDirectoryError", err)
	}
	if nd.Name() != name || nd.Mode.Type() != wantType {
		t.Errorf("NotDirectoryError = {Name: %q, Mode: %v}, want {Name: %q, type %v}", nd.Name(), nd.Mode, name, wantType)
	}
}

// Each producer reports the kind of file it found, and keeps reporting it
// after a directory takes the name.
func TestNotDirectoryError_CarriesTheModeEachProducerRead(t *testing.T) {
	refuse := map[string]func(t *testing.T, path string) (string, error){
		"EnsurePrivateDir": func(_ *testing.T, path string) (string, error) {
			_, err := EnsurePrivateDir(path)
			return path, err
		},
		"EnsureDataDir": func(_ *testing.T, path string) (string, error) {
			_, err := EnsureDataDir(path)
			return path, err
		},
		"CheckPrivateDir": func(_ *testing.T, path string) (string, error) {
			return path, CheckPrivateDir(path)
		},
		"CheckPrivateDirInRoot": func(t *testing.T, path string) (string, error) {
			root, err := os.OpenRoot(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			return filepath.Base(path), CheckPrivateDirInRoot(root, filepath.Base(path))
		},
		"RemoveFileInRoot of a name under it": func(t *testing.T, path string) (string, error) {
			root, err := os.OpenRoot(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			return filepath.Base(path), RemoveFileInRoot(root, filepath.Base(path)+"/x")
		},
	}
	context := map[string]string{
		// The open's own ENOTDIR, whose text repeats the verdict's. The
		// ensures judge through their parent's handle, as the rooted forms
		// do, so they open nothing at a file and hold no errno.
		"CheckPrivateDir":                     ": " + syscall.ENOTDIR.Error(),
		"RemoveFileInRoot of a name under it": ": a path component of the name",
	}
	for call, refuse := range refuse {
		t.Run(call, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "f")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			name, err := refuse(t, path)
			assertNotDirectory(t, err, name, 0)
			if context[call] == "" && errors.Is(err, syscall.ENOTDIR) {
				t.Errorf("err = %v, want no open's ENOTDIR: nothing was opened at the file", err)
			}
			msg := err.Error()
			if want := "filesafe: not a directory (type regular file)" + context[call]; msg != want {
				t.Errorf("message = %q, want %q", msg, want)
			}
			if rerr := os.Remove(path); rerr != nil {
				t.Fatal(rerr)
			}
			mkdirExact(t, path, 0o700)
			assertNotDirectory(t, err, name, 0)
			if err.Error() != msg {
				t.Errorf("message after a directory took the name = %q, want %q unchanged", err.Error(), msg)
			}
		})
	}
	t.Run("statOwnedDir on an open file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		_, err = statOwnedDir(f, "f", uidOf(os.Geteuid()))
		assertNotDirectory(t, err, "f", 0)
	})
	t.Run("occupantRefusal of a socket", func(t *testing.T) {
		occ := lstatOccupants(t)
		openErr := &fs.PathError{Op: "open", Path: "s", Err: syscall.EOPNOTSUPP}
		err := occupantRefusal(openErr, "s", found(occ.socket))
		assertNotDirectory(t, err, "s", os.ModeSocket)
		if !errors.Is(err, syscall.EOPNOTSUPP) {
			t.Errorf("occupantRefusal = %v, want it to wrap the open's EOPNOTSUPP", err)
		}
	})
}

// sysless hides a FileInfo's Sys, the case where ownership cannot be read.
type sysless struct{ os.FileInfo }

func (sysless) Sys() any { return nil }

func TestNotOwnedError_UndeterminedOwnerIsMinusOne(t *testing.T) {
	fi, err := os.Lstat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = ownerErr(sysless{fi}, "d", uidOf(os.Geteuid()))
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("ownerErr = %v, want it to match ErrNotOwned", err)
	}
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok {
		t.Fatalf("ownerErr = %v, want a *NotOwnedError", err)
	}
	if no.Name() != "d" || no.Owner != -1 || no.EUID != uidOf(os.Geteuid()) {
		t.Errorf("NotOwnedError = %+v, want {Name: d, Owner: -1, EUID: %d}", *no, uidOf(os.Geteuid()))
	}
	if want := "filesafe: not owned by the expected uid: ownership could not be determined"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

// ownedBy's Sys returns a *syscall.Stat_t with only Uid set, the one field
// ownerErr reads.
type ownedBy struct {
	os.FileInfo
	uid uint32
}

func (o ownedBy) Sys() any { return &syscall.Stat_t{Uid: o.uid} }

// A uid at or above 2^31 stays positive on 32-bit platforms, where int is
// 32 bits and -1 means undetermined.
func TestNotOwnedError_AUidPastInt32StaysPositive(t *testing.T) {
	fi, err := os.Lstat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = ownerErr(ownedBy{fi, 1 << 31}, "d", uidOf(os.Geteuid()))
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok {
		t.Fatalf("ownerErr = %v, want a *NotOwnedError", err)
	}
	if no.Owner != 1<<31 || no.EUID < 0 {
		t.Errorf("NotOwnedError = %+v, want Owner 2147483648 and a non-negative EUID", *no)
	}
	if want := "filesafe: not owned by the expected uid: owned by uid 2147483648, want the effective uid "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("message = %q, want it to start %q", err.Error(), want)
	}
}

func TestUidOf_UndoesTheInt32Wrap(t *testing.T) {
	for in, want := range map[int]int64{0: 0, 65534: 65534, -2: 4294967294, -1 << 31: 1 << 31} {
		if got := uidOf(in); got != want {
			t.Errorf("uidOf(%d) = %d, want %d", in, got, want)
		}
	}
}
