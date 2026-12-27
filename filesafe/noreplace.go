package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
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
// crash in between, or with an error that does not match fs.ErrExist when a server
// did not say whether the old name is gone.
//
// It does not flush. Call SyncDir on both folders where a crash must not undo it.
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

// MoveAside moves the file at path out of the way, for one that cannot be read, and
// returns its new name: path with suffix, such as ".corrupt", or else with ".1",
// ".2" and so on behind it, the first that is free. It keeps limit of them at most
// and never replaces one. With all of them taken the error matches fs.ErrExist and
// the file stays where it is, so a program that starts again and again does not fill
// the disk. The rules of RenameNoReplace hold.
func MoveAside(path, suffix string, limit int) (string, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return "", err
	}
	return moveAside(openAmbientDir, clean, suffix, limit)
}

// MoveAsideInRoot is MoveAside for a name inside root.
func MoveAsideInRoot(root *os.Root, name, suffix string, limit int) (string, error) {
	if root == nil {
		return "", fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootEntry(name)
	if err != nil {
		return "", err
	}
	return moveAside(openDirOf(root), clean, suffix, limit)
}

func moveAside(open func(string) (*os.Root, error), path, suffix string, limit int) (string, error) {
	if suffix == "" || strings.ContainsAny(suffix, "/\x00") || limit < 1 {
		return "", fmt.Errorf("%w: MoveAside needs a suffix without a slash and a limit of 1 or more", ErrInvalidArgument)
	}
	dir, err := openMoveDir(open, path)
	if err != nil {
		return "", err
	}
	defer dir.close()
	for i := range limit {
		aside := path + suffix
		if i > 0 {
			aside += "." + strconv.Itoa(i)
		}
		if err := moveOne(dir, path, dir, aside); !errors.Is(err, fs.ErrExist) {
			if err != nil {
				return "", err
			}
			return aside, nil
		}
	}
	return "", &NameError{name: new(path), Class: fs.ErrExist, Detail: "every name to move it aside to is taken"}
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
	if !onSMB(toDir.file) {
		errno = renameat2(fromDir.file, filepath.Base(from), toDir.file, filepath.Base(to))
	}
	if errno == syscall.EINVAL || errno == syscall.ENOSYS || errno == syscall.EOPNOTSUPP {
		return moveByLink(fromDir, from, toDir, to, errno)
	}
	return moveErr(from, to, errno)
}

// onSMB reports a folder on an SMB share. Linux looks at the new name there and
// then tells the server to replace it, so another machine's file could be lost.
func onSMB(dir *os.File) bool {
	var disk syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &disk); err != nil { //nolint:gosec // a descriptor
		return false
	}
	magic := uint32(disk.Type) //nolint:gosec // 32 bits, of a type that differs by machine
	return magic == 0xff534d42 || magic == 0xfe534d42
}

// moveByLink moves a regular file by a hard link, which refuses a taken name as the
// rename does, and then takes the old name away. lacking is why there was no
// rename. Once the link is made the file is never removed under its new name on a
// doubt: a server can have done what it reports as failed.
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
		return takeOldNameAway(fromDir, from, toDir, to)
	case errno == syscall.EPERM && !ownedByUs(file):
		return moveErr(from, to, errno) // Linux lets nobody link a file of another user (protected_hardlinks)
	case errno == syscall.EPERM, errno == syscall.EOPNOTSUPP, errno == syscall.ENOSYS, errno == syscall.EMLINK:
		return &NameError{name: new(from), Class: ErrNoReplaceUnsupported, cause: holdCause(errno)}
	default:
		return moveErr(from, to, errno)
	}
}

func ownedByUs(fi os.FileInfo) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || int64(stat.Uid) == int64(os.Geteuid())
}

// takeOldNameAway removes from after it was linked to to. Another program can have
// put a new file there since, and a look before a removal would not see it in time.
// So the old name is first renamed to one nobody else uses, and what is found there
// is removed only when it is the file that was linked.
func takeOldNameAway(fromDir moveDir, from string, toDir moveDir, to string) error {
	oldName, newName, away := filepath.Base(from), filepath.Base(to), randomTempName()
	linked, err := toDir.root.Lstat(newName)
	if err != nil {
		return derivedErr(from, "look at the moved file", err)
	}
	if err = rootRename(fromDir.root, oldName, away); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // gone already
		}
		if now, lookErr := fromDir.root.Lstat(oldName); lookErr == nil && os.SameFile(linked, now) && refused(err) {
			_ = toDir.root.Remove(newName) // nothing has moved, and the file is safe under its old name
		}
		return derivedErr(from, "remove the old name", err)
	}
	found, err := fromDir.root.Lstat(away)
	if err != nil {
		return derivedErr(from, "remove the old name", err)
	}
	if !os.SameFile(linked, found) {
		// It is the other program's new file: back with it, and if that program has
		// written once more by now, its newer file stays.
		if errno := linkat(fromDir.file, away, fromDir.file, oldName); errno != 0 && errno != syscall.EEXIST {
			return derivedErr(from, "put the other program's file back", rootRename(fromDir.root, away, oldName))
		}
	}
	return derivedErr(from, "remove the old name", fromDir.root.Remove(away))
}

// refused reports an error by which the system says that it did nothing.
func refused(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EBUSY)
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

func linkat(fromDir *os.File, from string, toDir *os.File, to string) syscall.Errno {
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
