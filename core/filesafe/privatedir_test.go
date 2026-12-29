package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestOpenPrivateDirRepairsWidenedCreate pins that a directory this call
// created, whose mode came back WIDER than 0700, is repaired.
//
// A new directory inherits its parent's S_ISGID on Linux (mkdir(2),
// fs/inode.c inode_init_owner). The fixture is verified before the assertion,
// so a kernel that stops widening fails the test as INVALID rather than
// passing vacuously.
func TestOpenPrivateDirRepairsWidenedCreate(t *testing.T) {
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

	dir := filepath.Join(parent, "state")
	if _, err := judged(OpenPrivateDir(dir)); err != nil {
		t.Fatalf("OpenPrivateDir(%s) = %v, want nil", dir, err)
	}
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o: the widening survived the repair", onDisk, privateDirMode)
	}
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

// TestOpenPrivateDirRefusesPlantedOccupant pins the refusals of two more
// things a local user winning the name race could leave there, beside
// TestOpenDirs_refuse's.
//
// The FIFO case also has to RETURN: open(2) on a pipe with no writer
// blocks indefinitely, so a hang here is itself the finding.
func TestOpenPrivateDirRefusesPlantedOccupant(t *testing.T) {
	t.Parallel()
	tests := []struct {
		plant func(t *testing.T, path string)
		name  string
		want  error
	}{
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

			if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, tt.want) {
				t.Errorf("OpenPrivateDir(%s planted) = %v, want %v", tt.name, err, tt.want)
			}
		})
	}
}

// TestOpenPrivateDirRefusesForeignOwner pins that a perfectly-moded
// 0700 directory owned by another uid is still refused: its owner could
// rename or replace it after the verdict returns.
//
// Needs privilege to chown a directory away, so it skips rather than
// faking the ownership under test.
func TestOpenPrivateDirRefusesForeignOwner(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		t.Skip("needs privilege to create a directory owned by another uid")
	}
	dir := filepath.Join(t.TempDir(), "state")
	mkdirExact(t, dir, privateDirMode)
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatalf("chown: %v", err)
	}

	_, err := judged(OpenPrivateDir(dir))
	if !errors.Is(err, ErrNotOwned) {
		t.Errorf("OpenPrivateDir(foreign-owned 0700) = %v, want ErrNotOwned", err)
	}
}

// TestOpenPrivateDirRepairsACreateTheFilesystemWidened pins the same repair of
// a mode that lets others in: the hook stores 0770 between the mkdir and the
// open, the mode a 0700 mkdir stores on ZFS with nfs4acl, and the reach is the
// repaired directory's. Serial: the hook is package state.
func TestOpenPrivateDirRepairsACreateTheFilesystemWidened(t *testing.T) {
	withoutLists(t)
	privateDirCreatedHook = func(dir string) {
		if err := os.Chmod(dir, 0o770); err != nil {
			t.Errorf("widen %s: %v", dir, err)
		}
	}
	t.Cleanup(func() { privateDirCreatedHook = nil })

	dir := filepath.Join(t.TempDir(), "state")
	reach, err := judged(OpenPrivateDir(dir))
	if err != nil {
		t.Fatalf("OpenPrivateDir(%s) = %v, want nil", dir, err)
	}
	assertReach(t, reach, nil)
	if onDisk := permOf(t, dir); onDisk != privateDirMode {
		t.Errorf("directory is %#o on disk, want %#o: the widening survived the repair", onDisk, privateDirMode)
	}
}

// A chmod of a directory the call created that fails for a reason other than
// EPERM fails the call. Serial: enforceMode is package state.
func TestOpenPrivateDir_AFailedCreateChmodFails(t *testing.T) {
	stubChmodErrno(t, syscall.EIO)
	if _, err := judged(OpenPrivateDir(filepath.Join(t.TempDir(), "keys"))); !errors.Is(err, syscall.EIO) {
		t.Errorf("OpenPrivateDir(chmod EIO) = %v, want EIO", err)
	}
}

// TestOpenPrivateDirRejectsBadPaths pins that the path gate fires
// before anything is created.
func TestOpenPrivateDirRejectsBadPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dir  string
		want error
	}{
		{"empty", "", ErrEmptyPath},
		{"null_byte", "/tmp/a\x00b", ErrUnsafePath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := judged(OpenPrivateDir(tt.dir)); !errors.Is(err, tt.want) {
				t.Errorf("OpenPrivateDir(%q) = %v, want %v", tt.dir, err, tt.want)
			}
		})
	}
}

// TestOpenPrivateDirDoesNotCreateParents pins the one-level contract:
// a missing ancestor is the caller's to establish. An os.MkdirAll here
// would create ancestors this function never inspected.
func TestOpenPrivateDirDoesNotCreateParents(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "missing", "state")

	if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("OpenPrivateDir(%s) = %v, want an fs.ErrNotExist match", dir, err)
	}
	if _, err := os.Lstat(filepath.Join(base, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the missing parent exists after the call (lstat = %v); one level means one level", err)
	}
}

// TestOpenPrivateDirRefusesAPlantedSocket pins ErrNotDirectory for a Unix
// socket at the name (docs/durability.md), the occupant whose O_DIRECTORY
// open answers ENOTDIR on Linux and macOS but EOPNOTSUPP on OpenBSD, NetBSD
// and DragonFly, which test the socket type first.
func TestOpenPrivateDirRefusesAPlantedSocket(t *testing.T) {
	t.Parallel()
	_, parent := shortTestRoot(t)
	dir := filepath.Join(parent, "s")
	listenUnixForTest(t, dir)

	if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, ErrNotDirectory) {
		t.Errorf("OpenPrivateDir(socket planted) = %v, want ErrNotDirectory", err)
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
		"OpenPrivateDir": func(_ *testing.T, path string) (string, error) {
			_, err := judged(OpenPrivateDir(path))
			return path, err
		},
		"OpenDataDir": func(_ *testing.T, path string) (string, error) {
			_, err := judged(OpenDataDir(path))
			return path, err
		},
		"CheckDataDir": func(_ *testing.T, path string) (string, error) {
			return path, errOf(CheckDataDir(path))
		},
		"CheckDataDirInRoot": func(t *testing.T, path string) (string, error) {
			root, err := os.OpenRoot(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			return filepath.Base(path), errOf(CheckDataDirInRoot(root, filepath.Base(path)))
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
		// open forms judge through their parent's handle, as the rooted check
		// does, so they open nothing at a file and hold no errno.
		"CheckDataDir":                        ": " + syscall.ENOTDIR.Error(),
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
		_, err = statOwnedDir(f, "f")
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
	err = ownerErr(sysless{fi}, "d")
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
	err = ownerErr(ownedBy{fi, 1 << 31}, "d")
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
