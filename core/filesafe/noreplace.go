package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// ErrNoReplaceUnsupported is returned by RenameNoReplace, MoveAside and their
// *InRoot forms where the filesystem refuses both a rename that replaces nothing
// and, for a regular file, a hard link; also for a folder moved into itself. Nothing
// was moved. Match with errors.Is.
var ErrNoReplaceUnsupported = errors.New("filesafe: the filesystem refused to move without replacing")

// RenameNoReplace moves from to to, two absolute paths on one mount, and never
// replaces what is there: a taken name is an error matching fs.ErrExist and leaves
// both as they were, also where another program takes the name at the same moment.
// A file, a folder or a symlink itself is moved. Where the filesystem has no such
// rename, as NFS and SMB have none, a regular file is moved by a hard link and the
// removal of the old name; anything else is ErrNoReplaceUnsupported. It never checks
// and then renames.
//
// By a link the file is never lost, but it can be left under both names: after a
// crash in between, with an error that does not match fs.ErrExist when the old name
// could not be removed, or with one that does when an NFS server made the link and
// its answer was lost. Nobody else may write the old name meanwhile: a file
// saved there in the instant before its removal would go with it.
//
// Sync a file you have just written before you move it, and call SyncDir on both
// folders after it where a crash must not undo the move.
func RenameNoReplace(from, to string) error {
	cleanFrom, err := validateAbsClean(from)
	if err != nil {
		return err
	}
	cleanTo, err := validateAbsClean(to)
	if err != nil {
		return err
	}
	return moveBetween(openAmbientDir, cleanFrom, cleanTo)
}

// RenameNoReplaceInRoot is RenameNoReplace for two names inside root, which no
// symlink or ".." can leave.
func RenameNoReplaceInRoot(root *os.Root, from, to string) error {
	if root == nil {
		return fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	cleanFrom, err := validateRootEntry(from)
	if err != nil {
		return err
	}
	cleanTo, err := validateRootEntry(to)
	if err != nil {
		return err
	}
	return moveBetween(openDirOf(root), cleanFrom, cleanTo)
}

// asideInfix stands between a file's name and the time it was put aside.
const asideInfix = ".unreadable-"

// asideTime is how that time is written.
const asideTime = "20060102T150405Z"

// maxAside is how many files of one name are kept aside.
const maxAside = 5

// asideNow is time.Now, a package var so a test can put two aside in one second.
var asideNow = time.Now

// MoveAside moves the file at path out of the way, for one that cannot be read, and
// returns its new name: path with ".unreadable-" and the time in UTC, such as
// "state.json.unreadable-20261231T031500Z". It never replaces a file and never deletes
// one. With five of them there the error matches fs.ErrExist and the file stays where it
// is: a program that starts again and again does not fill the disk, and the first one,
// often the one with a person's data, is not lost. The rules of RenameNoReplace hold, so
// call it under the lease of the state it belongs to: on a share, a second start could
// otherwise take away the fresh file of the first.
func MoveAside(path string) (string, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return "", err
	}
	return moveAside(openAmbientDir, clean)
}

// MoveAsideInRoot is MoveAside for a name inside root.
func MoveAsideInRoot(root *os.Root, name string) (string, error) {
	if root == nil {
		return "", fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootEntry(name)
	if err != nil {
		return "", err
	}
	return moveAside(openDirOf(root), clean)
}

func moveAside(open func(string) (*os.Root, error), path string) (string, error) {
	dir, err := openMoveDir(open, path)
	if err != nil {
		return "", err
	}
	defer dir.close()
	there, err := fs.ReadDir(dir.root.FS(), ".")
	if err != nil {
		return "", derivedErr(path, "read the folder of the name", err)
	}
	prefix, kept := filepath.Base(path)+asideInfix, 0
	for _, e := range there {
		at, ours := strings.CutPrefix(e.Name(), prefix)
		if _, err := time.Parse(asideTime, at); ours && err == nil {
			kept++
		}
	}
	at := asideNow().UTC()
	for tries := 0; kept < maxAside && tries < maxAside; tries++ {
		aside := path + asideInfix + at.Format(asideTime)
		at = at.Add(time.Second) // the next name, where this one is taken
		if err := moveOne(dir, path, dir, aside); !errors.Is(err, fs.ErrExist) {
			if err != nil {
				return "", err
			}
			return aside, nil
		}
	}
	if _, err := dir.root.Lstat(filepath.Base(path)); err != nil {
		return "", derivedErr(path, "move the file", err) // gone, as another start can have moved it
	}
	return "", &NameError{name: new(path), Class: fs.ErrExist, Detail: "five files of this name are kept aside already"}
}

func moveBetween(open func(string) (*os.Root, error), from, to string) error {
	fromDir, err := openMoveDir(open, from)
	if err != nil {
		return err
	}
	defer fromDir.close()
	toDir, err := openMoveDir(open, to)
	if err != nil {
		return err
	}
	defer toDir.close()
	return moveOne(fromDir, from, toDir, to)
}

// openAmbientDir and openDirOf open a folder by a name that a FIFO in its place does
// not hang.
func openAmbientDir(dir string) (*os.Root, error) { return os.OpenRoot(dirOpenName(dir)) }

func openDirOf(root *os.Root) func(string) (*os.Root, error) {
	return func(dir string) (*os.Root, error) { return root.OpenRoot(childDirOpenName(dir)) }
}

// moveDir is a folder a move works in, opened once.
type moveDir struct {
	root *os.Root
	file *os.File
}

func openMoveDir(open func(string) (*os.Root, error), path string) (d moveDir, err error) {
	if d.root, err = open(filepath.Dir(path)); err != nil {
		return d, derivedErr(path, "open the folder of the name", err)
	}
	if d.file, err = openDirInRoot(d.root, "."); err != nil {
		_ = d.root.Close()
		return d, derivedErr(path, "open the folder of the name", err)
	}
	return d, nil
}

func (d moveDir) close() {
	_ = d.file.Close()
	_ = d.root.Close()
}

func moveOne(fromDir moveDir, from string, toDir moveDir, to string) error {
	errno := syscall.EOPNOTSUPP
	// On SMB, Linux looks at the new name and then tells the server to replace it, so
	// another machine's file could be lost.
	if !onSMB(toDir.file) {
		errno = renameat2(fromDir.file, filepath.Base(from), toDir.file, filepath.Base(to))
	}
	if errno == syscall.EINVAL || errno == syscall.ENOSYS || errno == syscall.EOPNOTSUPP {
		return moveByLink(fromDir, from, toDir, to, errno)
	}
	return moveErr(from, to, errno)
}

// moveByLink moves a regular file by a hard link, which refuses a taken name as the
// rename does, and then removes the old name. lacking is why there was no rename. It
// undoes nothing: a server can have done what it reports as failed, and a file under
// two names is not lost.
func moveByLink(fromDir moveDir, from string, toDir moveDir, to string, lacking syscall.Errno) error {
	oldName, newName := filepath.Base(from), filepath.Base(to)
	file, err := fromDir.root.Lstat(oldName)
	if err != nil {
		return derivedErr(from, "move the file", err)
	}
	if !file.Mode().IsRegular() {
		return &NameError{name: new(from), Class: ErrNoReplaceUnsupported, cause: holdCause(lacking)}
	}
	switch errno := linkat(fromDir.file, oldName, toDir.file, newName); {
	case errno == 0:
	case errno == syscall.EPERM && !ownedByUs(file):
		return moveErr(from, to, errno) // Linux lets nobody link a file of another user (protected_hardlinks)
	case errno == syscall.EPERM, errno == syscall.EOPNOTSUPP, errno == syscall.ENOSYS, errno == syscall.EMLINK:
		return &NameError{name: new(from), Class: ErrNoReplaceUnsupported, cause: holdCause(errno)}
	default:
		return moveErr(from, to, errno)
	}
	// A power cut must not keep the removal and lose the link.
	if err = syncDirFile(toDir.file); err != nil {
		return derivedErr(to, "flush the new name", err)
	}
	return removeOldName(fromDir, from, file)
}

// removeOldName removes from while it is still file.
func removeOldName(dir moveDir, from string, file os.FileInfo) error {
	name := filepath.Base(from)
	now, err := dir.root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return derivedErr(from, "remove the old name", err)
	case !os.SameFile(file, now):
		return nil // somebody has saved a new file there
	}
	if err := dir.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return derivedErr(from, "remove the old name", err)
	}
	return nil
}

func ownedByUs(fi os.FileInfo) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || int64(stat.Uid) == int64(os.Geteuid())
}

func moveErr(from, to string, errno syscall.Errno) error {
	switch errno {
	case 0:
		return nil
	case syscall.EEXIST:
		return &NameError{name: new(to), Class: fs.ErrExist, cause: holdCause(errno)}
	}
	return &NameError{name: new(from), Detail: "move the file", cause: holdCause(errno)}
}

// renameat2Number is the system call's number, which package syscall does not have;
// 0 on a machine not listed, where the link takes its place.
var renameat2Number = map[string]uintptr{
	"386": 353, "amd64": 316, "arm": 382, "arm64": 276, "loong64": 276, "riscv64": 276, "ppc64le": 357, "s390x": 347,
}[runtime.GOARCH]

// renameat2 is a var so that a test can take it away.
var renameat2 = func(fromDir *os.File, from string, toDir *os.File, to string) syscall.Errno {
	if renameat2Number == 0 {
		return syscall.ENOSYS
	}
	const noReplace = 1
	return twoNames(renameat2Number, fromDir, from, toDir, to, noReplace)
}

// linkat is a var for the same reason.
var linkat = func(fromDir *os.File, from string, toDir *os.File, to string) syscall.Errno {
	return twoNames(syscall.SYS_LINKAT, fromDir, from, toDir, to, 0)
}

// twoNames makes a system call on two names, each in an open folder.
func twoNames(call uintptr, fromDir *os.File, from string, toDir *os.File, to string, flags uintptr) syscall.Errno {
	oldName, err := syscall.BytePtrFromString(from)
	if err != nil {
		return syscall.EINVAL
	}
	newName, err := syscall.BytePtrFromString(to)
	if err != nil {
		return syscall.EINVAL
	}
	for {
		_, _, errno := syscall.Syscall6(call, fromDir.Fd(), uintptr(unsafe.Pointer(oldName)), toDir.Fd(), uintptr(unsafe.Pointer(newName)), flags, 0) //nolint:gosec // two C strings for the kernel
		if errno != syscall.EINTR {
			runtime.KeepAlive(fromDir)
			runtime.KeepAlive(toDir)
			return errno
		}
	}
}
