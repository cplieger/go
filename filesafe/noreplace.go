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
// *InRoot forms where the filesystem can neither rename without replacing nor, for
// a regular file, make a hard link. Nothing was moved. Match with errors.Is.
var ErrNoReplaceUnsupported = errors.New("filesafe: the filesystem cannot move without replacing")

// RenameNoReplace moves from to to, two absolute paths on one mount, and never
// replaces what is there: a taken name is an error matching fs.ErrExist and leaves
// both as they were, also where another program takes the name at the same moment.
// A file, a folder or a symlink itself is moved. Where the filesystem has no such
// rename, as NFS has none, a regular file is moved by a hard link and the removal of
// the old name, so a crash in between leaves it under both; anything else is
// ErrNoReplaceUnsupported. It never checks and then renames.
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
	return moveBetween(os.OpenRoot, cleanFrom, cleanTo)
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
	return moveBetween(root.OpenRoot, cleanFrom, cleanTo)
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
	return moveAside(os.OpenRoot, clean, suffix, limit)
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
	return moveAside(root.OpenRoot, clean, suffix, limit)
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
	oldName, newName := filepath.Base(from), filepath.Base(to)
	errno := renameat2(fromDir.file, oldName, toDir.file, newName)
	if errno == syscall.EINVAL || errno == syscall.ENOSYS || errno == syscall.EOPNOTSUPP {
		return moveByLink(fromDir, from, toDir, to, errno)
	}
	return moveErr(from, to, errno)
}

// moveByLink moves a regular file by a hard link, which refuses a taken name as the
// rename does, and removes the old name. lacking is why the rename was refused.
func moveByLink(fromDir moveDir, from string, toDir moveDir, to string, lacking syscall.Errno) error {
	oldName, newName := filepath.Base(from), filepath.Base(to)
	before, err := fromDir.root.Lstat(oldName)
	if err != nil {
		return derivedErr(from, "move the file", err)
	}
	if !before.Mode().IsRegular() {
		return &NameError{name: new(from), Class: ErrNoReplaceUnsupported, cause: holdCause(lacking)}
	}
	switch errno := linkat(fromDir.file, oldName, toDir.file, newName); errno {
	case 0:
	case syscall.EPERM, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.EMLINK:
		return &NameError{name: new(from), Class: ErrNoReplaceUnsupported, cause: holdCause(errno)}
	default:
		return moveErr(from, to, errno)
	}
	// Another program can have put a new file at the old name by now.
	if now, err := fromDir.root.Lstat(oldName); err != nil || !os.SameFile(before, now) {
		return nil
	}
	if err := fromDir.root.Remove(oldName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		_ = toDir.root.Remove(newName) // the file is under its old name still
		return derivedErr(from, "remove the old name", err)
	}
	return nil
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
