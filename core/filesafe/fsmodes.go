package filesafe

import (
	"errors"
	"os"
	"syscall"
)

// fsMagicFn returns the filesystem type of fd's object. It is replaced in
// tests, which cannot mount a FAT or SMB filesystem.
var fsMagicFn = func(fd int) (uint32, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &st); err != nil {
		return 0, err
	}
	// f_type is a signed word, so CIFS's magic is negative on 32-bit GOARCHes.
	return uint32(st.Type), nil
}

// Filesystems whose modes are set at mount time or by a server, not stored
// per object (linux/magic.h), so their mode bits show nothing.
const (
	msdosMagic uint32 = 0x4d44
	exfatMagic uint32 = 0x2011bab0
	smbMagic   uint32 = 0x517b
	cifsMagic  uint32 = 0xff534d42
	smb2Magic  uint32 = 0xfe534d42
	fuseMagic  uint32 = 0x65735546
)

// fsMagicOf returns the type of the filesystem f's object lives on.
func fsMagicOf(f *os.File) (magic uint32, err error) {
	err = withFD(f, func(fd int) (err error) {
		magic, err = fsMagicFn(fd)
		return err
	})
	if err == nil && magic == 0 {
		// Linux 5.10's SMB client answers so when it could not ask the server.
		err = errNoMagic
	}
	return magic, err
}

var errNoMagic = errors.New("filesafe: the filesystem does not say what it is")

// onSMB reports that f's object lives on an SMB share, or that nobody can tell: a move by
// a link is right everywhere.
func onSMB(f *os.File) bool {
	magic, err := fsMagicOf(f)
	return err != nil || magic == cifsMagic || magic == smb2Magic
}

// deniesHeldLocks reports that EACCES from flock can mean on f's filesystem that somebody
// holds the lock: SMB says it so, and a FUSE program can hand on what a share below it says.
func deniesHeldLocks(f *os.File) bool {
	magic, err := fsMagicOf(f)
	return err != nil || magic == cifsMagic || magic == smb2Magic || magic == fuseMagic
}

// modesEnforced reports whether the filesystem f's object lives on stores
// and enforces its mode bits, false when fstatfs does not answer.
func modesEnforced(f *os.File) bool {
	magic, err := fsMagicOf(f)
	if err != nil {
		return false
	}
	switch magic {
	case msdosMagic, exfatMagic, smbMagic, cifsMagic, smb2Magic:
		return false
	}
	return true
}
