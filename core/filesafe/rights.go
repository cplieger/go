package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// Every user means those who are neither the owner nor in the group. Whom the
// group or an access list lets in is the choice of whoever runs the machine.
const (
	everyone      fs.FileMode = 0o007
	everyoneWrite fs.FileMode = 0o002
	everyoneRead  fs.FileMode = 0o004
)

// CheckPrivate refuses a file or folder that another user could have changed:
// [ErrNotOurs] when this process's user does not own it, [ErrOpenToWrite] when
// every user can write to it. A folder with the sticky bit passes, since there
// nobody can replace a file of ours. Take info from the opened file, so that it
// is about the file that is read. The error has the name in info, not the path.
func CheckPrivate(info fs.FileInfo) error {
	return pathError("check", info.Name(), checkPrivate(info))
}

func checkPrivate(info fs.FileInfo) error {
	owner, ok := info.Sys().(*syscall.Stat_t)
	mode := info.Mode()
	switch {
	case mode.Type() == fs.ModeSymlink: // its own rights say nothing
		return ErrLink
	case !ok || int(owner.Uid) != os.Geteuid():
		return ErrNotOurs
	case mode&everyoneWrite != 0 && (!info.IsDir() || mode&fs.ModeSticky == 0):
		return ErrOpenToWrite
	}
	return nil
}

// OpenToAll reports whether every user can read the file or list the folder.
// That is worth one warning; some disks give no choice.
func OpenToAll(info fs.FileInfo) bool { return info.Mode()&everyoneRead != 0 }

// setRights gives f the rights mode. The umask narrows what a file is made
// with, and a folder can hand down more, so what counts is what the file system
// shows afterwards. Some store no rights at all (SMB, FAT) or their own (ZFS
// with access lists: 0770 for everything), with an error or without. That is
// good enough unless every user could write to a file whose final rights keep
// them out.
func setRights(f *os.File, mode, final fs.FileMode) error {
	err := f.Chmod(mode)
	if err != nil && !errors.Is(err, fs.ErrPermission) && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return checkStored(info.Mode(), final)
}

func checkStored(stored, final fs.FileMode) error {
	if final&everyone == 0 && stored&everyoneWrite != 0 {
		return ErrOpenToWrite
	}
	return nil
}
