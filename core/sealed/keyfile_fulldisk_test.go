package sealed

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/filesafe/filesafetest"
)

// disk is what the seams under an open's confirmation of the key file it
// found answer, nil for the real call's own, and the order they ran in.
type disk struct {
	// touch and touchAgain are the two changes of the directory's times,
	// before the syncs and after them.
	touch, file, dir, touchAgain error
	notDurable                   bool
	steps                        []string
}

// stubDisk puts d under the three calls that reach the disk, for the test.
func stubDisk(t *testing.T, d *disk) {
	t.Helper()
	oldTimes, oldFile, oldDir := chtimesInRoot, syncFile, syncDirInRoot
	t.Cleanup(func() { chtimesInRoot, syncFile, syncDirInRoot = oldTimes, oldFile, oldDir })
	chtimesInRoot = func(root *os.Root, name string, atime, mtime time.Time) error {
		answer := d.touch
		if len(d.steps) > 0 {
			answer = d.touchAgain
		}
		d.steps = append(d.steps, "times "+name)
		if answer != nil {
			return &os.PathError{Op: "chtimes", Path: name, Err: answer}
		}
		return oldTimes(root, name, atime, mtime)
	}
	syncFile = func(f *os.File) error {
		d.steps = append(d.steps, "file "+filepath.Base(f.Name()))
		if d.file != nil {
			return &os.PathError{Op: "sync", Path: f.Name(), Err: d.file}
		}
		return oldFile(f)
	}
	syncDirInRoot = func(root *os.Root, name string, opts ...filesafe.SyncDirOption) (filesafe.SyncDirResult, error) {
		d.steps = append(d.steps, "dir "+name)
		if d.dir != nil {
			return filesafe.SyncDirResult{}, d.dir
		}
		res, err := oldDir(root, name, opts...)
		res.Durable = res.Durable && !d.notDurable
		return res, err
	}
}

// writesFail makes each write of a key file fail in phase with errs while
// the flag it returns is on.
func writesFail(t *testing.T, phase filesafe.WritePhase, errs ...error) *bool {
	t.Helper()
	on := true
	stubWriteFile(t, func(ctx context.Context, root *os.Root, name string, data []byte, opts ...filesafe.WriteOption) (filesafe.Result, error) {
		if on {
			return filesafe.Result{}, filesafetest.WriteError(phase, errors.Join(errs...))
		}
		return filesafe.WriteFileInRoot(ctx, root, name, data, opts...)
	})
	return &on
}

// noRoomLines returns the sealed.file.no_room lines h kept.
func noRoomLines(h *logRecorder) []string {
	return slices.DeleteFunc(h.got(), func(l string) bool { return !strings.HasPrefix(l, "WARN sealed.file.no_room ") })
}

// TestOpenOnAFullDisk checks an open whose write of the key file it found
// had no room (write(2) ENOSPC, EDQUOT): it serves the keys once the disk
// took a change and synced it. The file at the path is the one found, one
// warning says why it was not written, and rotate works once there is room.
func TestOpenOnAFullDisk(t *testing.T) {
	text := keyFileText(t, "one key")
	k1 := KeyIDs{Current: vectorIDs(t)["K1"]}
	for _, tc := range []struct {
		name   string
		phase  filesafe.WritePhase
		errno  syscall.Errno
		reason string
		touch  error
	}{
		{"no space for the bytes", filesafe.PhaseTempWrite, syscall.ENOSPC, "no space left on device", nil},
		{"no space for a new file", filesafe.PhaseTempCreate, syscall.ENOSPC, "no space left on device", nil},
		{"quota spent", filesafe.PhaseTempWrite, syscall.EDQUOT, "disk quota exceeded", nil},
		{"no space for new times either", filesafe.PhaseTempCreate, syscall.ENOSPC, "no space left on device", syscall.ENOSPC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := privateDir(t)
			path := writeKeyFile(t, dir, text, 0o400)
			before := statePath(t, path)
			failing := writesFail(t, tc.phase, tc.errno)
			d := &disk{touch: tc.touch, touchAgain: tc.touch}
			stubDisk(t, d)
			h := new(logRecorder)
			f := openKeyFile(t, path, WithLogger(slog.New(h)))
			if got := f.Sealer().KeyIDs(); got != k1 {
				t.Errorf("KeyIDs = %+v, want %+v", got, k1)
			}
			checkUnchanged(t, path, before)
			checkEntries(t, dir, "sealing.key", "sealing.key.lock")
			if want := []string{"times .", "file sealing.key", "dir .", "times ."}; !slices.Equal(d.steps, want) {
				t.Errorf("the disk was asked %q, want %q", d.steps, want)
			}
			want := []string{"WARN sealed.file.no_room file=key_file error=" + tc.reason +
				" detail=free space or raise the quota on the key file's disk, no key can be made or changed until then"}
			if got := noRoomLines(h); !slices.Equal(got, want) {
				t.Errorf("the open logged %q, want %q", got, want)
			}
			*failing = false
			if err := f.rotate(t.Context()); err != nil {
				t.Fatalf("rotate once there is room: %v", err)
			}
			if got := f.Sealer().KeyIDs().Previous; got != k1.Current {
				t.Errorf("the previous key after a rotation = %s, want %s", got, k1.Current)
			}
		})
	}
}

// TestOpenOnAFullDiskKeepsIdentity checks that a KeyFile a full disk's open
// answered knows the file it serves: rotate refuses another file put at the
// path later, though it holds the same key.
func TestOpenOnAFullDiskKeepsIdentity(t *testing.T) {
	path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
	failing := writesFail(t, filesafe.PhaseTempWrite, syscall.ENOSPC)
	f := openKeyFile(t, path)
	*failing = false
	replaceKeyFile(t, path, keyFileText(t, "one key"))
	if err := f.rotate(t.Context()); !errors.Is(err, ErrKeyFileChanged) {
		t.Errorf("rotate over another file = %v, want ErrKeyFileChanged", err)
	}
}

// replaceKeyFile renames a new file holding text over the key file at path.
func replaceKeyFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// TestOpenOnAFullDiskUnconfirmed checks that a full disk's open serves no
// key the disk cannot confirm: one that refuses a change or fails a sync.
// ext4 on this machine takes the first change after a failed journal commit
// and fails the sync after it; ext4 on an NFS server shows its failure only
// to a second change.
// The answer is ErrNotDurable with that cause and the write's, no lease is
// held and no warning says the file is served.
func TestOpenOnAFullDiskUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		disk  disk
		cause error
		text  string
		steps int
	}{
		{"a change refused", disk{touch: syscall.EROFS}, syscall.EROFS, "read-only file system", 1},
		{"an earlier commit failed", disk{file: syscall.EROFS}, syscall.EROFS, "read-only file system", 2},
		{"an earlier commit failed on a server", disk{touchAgain: syscall.EROFS}, syscall.EROFS, "read-only file system", 4},
		{"the file's sync fails", disk{file: syscall.EIO}, syscall.EIO, "input/output error", 2},
		{"the directory's sync fails", disk{dir: syscall.EIO}, syscall.EIO, "input/output error", 3},
		{"no directory sync", disk{notDurable: true}, filesafe.ErrParentNotSynced, "parent directory not synced", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
			before := statePath(t, path)
			writesFail(t, filesafe.PhaseTempCreate, syscall.ENOSPC)
			stubDisk(t, &tc.disk)
			h := new(logRecorder)
			f, err := OpenKeyFile(t.Context(), path, WithLogger(slog.New(h)))
			checkRefusal(t, f, err, path, []error{ErrNotDurable, tc.cause, syscall.ENOSPC}, []error{ErrKeyFileChanged, ErrUnsafeKeyFile})
			if want := "sealed: key file write not durable: no room to write it again: " + tc.text; err.Error() != want {
				t.Errorf("OpenKeyFile = %q, want %q", err, want)
			}
			if len(tc.disk.steps) != tc.steps {
				t.Errorf("the disk was asked %q, want %d steps", tc.disk.steps, tc.steps)
			}
			checkNoLease(t, path)
			checkUnchanged(t, path, before)
			if got := noRoomLines(h); len(got) != 0 {
				t.Errorf("the refused open logged %q, want nothing", got)
			}
		})
	}
}

// TestOpenFailedWriteWithRoom checks that only a write that failed before
// its rename, and for nothing but room, is made up for by a confirmation:
// any other failure is refused with the disk asked nothing.
func TestOpenFailedWriteWithRoom(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase filesafe.WritePhase
		errs  []error
	}{
		{"an I/O error", filesafe.PhaseTempWrite, []error{syscall.EIO}},
		{"a read-only filesystem", filesafe.PhaseTempCreate, []error{syscall.EROFS}},
		{"no permission", filesafe.PhaseTempCreate, []error{syscall.EACCES}},
		{"no space at the rename", filesafe.PhaseRename, []error{syscall.ENOSPC}},
		{"no space beside an I/O error", filesafe.PhaseTempWrite, []error{syscall.ENOSPC, syscall.EIO}},
		{"no errno", filesafe.PhaseTempWrite, []error{os.ErrClosed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeKeyFile(t, privateDir(t), keyFileText(t, "one key"), 0o600)
			writesFail(t, tc.phase, tc.errs...)
			d := new(disk)
			stubDisk(t, d)
			f, err := OpenKeyFile(t.Context(), path)
			checkRefusal(t, f, err, path, append([]error{ErrNotDurable}, tc.errs...), nil)
			checkNoLease(t, path)
			if len(d.steps) != 0 {
				t.Errorf("the disk was asked %q, want nothing", d.steps)
			}
		})
	}
}

// TestOpenOnAFullDiskReplaced checks that a full disk's open serves no key
// read from a file or a directory that something replaced before the disk
// confirmed it: ErrKeyFileChanged, ErrUnsafeKeyFile for a file given to
// another user, or the read's own cause where nothing is left at the path.
func TestOpenOnAFullDiskReplaced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir, path string)
		is     error
		isNot  error
	}{
		{"another file with the same key", func(t *testing.T, _, path string) {
			replaceKeyFile(t, path, keyFileText(t, "one key"))
		}, ErrKeyFileChanged, ErrNotDurable},
		{"other bytes in the same file", func(t *testing.T, _, path string) {
			if err := os.WriteFile(path, []byte(keyFileText(t, "two keys")), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ErrKeyFileChanged, ErrNotDurable},
		{"no key file in the same file", func(t *testing.T, _, path string) {
			if err := os.WriteFile(path, []byte("no key file"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ErrKeyFileChanged, ErrNotDurable},
		{"nothing", func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, ErrNotDurable, ErrKeyFileChanged},
		{"another owner", func(t *testing.T, _, _ string) {
			stubGeteuid(t, os.Geteuid()+1)
		}, ErrUnsafeKeyFile, ErrNotDurable},
		{"another directory", func(t *testing.T, dir, _ string) {
			if err := os.Rename(dir, dir+".away"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}, ErrKeyFileChanged, ErrNotDurable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(privateDir(t), "keys")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writeKeyFile(t, dir, keyFileText(t, "one key"), 0o600)
			writesFail(t, filesafe.PhaseTempWrite, syscall.ENOSPC)
			stubDisk(t, new(disk))
			sync := syncDirInRoot
			syncDirInRoot = func(root *os.Root, name string, opts ...filesafe.SyncDirOption) (filesafe.SyncDirResult, error) {
				tc.change(t, dir, path)
				return sync(root, name, opts...)
			}
			f, err := OpenKeyFile(t.Context(), path)
			if f != nil {
				_ = f.Close()
				t.Fatalf("OpenKeyFile = a KeyFile, %v; want none", err)
			}
			if !errors.Is(err, tc.is) || errors.Is(err, tc.isNot) {
				t.Errorf("OpenKeyFile = %v, want %v and not %v", err, tc.is, tc.isNot)
			}
		})
	}
}
