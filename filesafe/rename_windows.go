package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// Win32 codes for a replace refused by another handle; syscall names only
// ERROR_ACCESS_DENIED (https://learn.microsoft.com/windows/win32/debug/system-error-codes--0-499-).
const (
	errSharingViolation syscall.Errno = 32
	errLockViolation    syscall.Errno = 33
)

// renameRetryDelays are the waits between replace attempts: 7 attempts over
// 630 ms. Scanners and indexers usually release a file within tens of
// milliseconds, and a write that blocks its caller much past half a second
// is worse than a clear ErrFileBusy.
var renameRetryDelays = []time.Duration{
	10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
	80 * time.Millisecond, 160 * time.Millisecond, 320 * time.Millisecond,
}

// nonDurableVolumes holds the serial of each volume already logged as unable
// to report a durable write, so each is logged once per process.
var nonDurableVolumes sync.Map

var (
	procGetVolumeInformationByHandleW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetVolumeInformationByHandleW")
	procNtQueryVolumeInformationFile  = syscall.NewLazyDLL("ntdll.dll").NewProc("NtQueryVolumeInformationFile")
)

// FileFsDeviceInformation and its FILE_REMOTE_DEVICE characteristic, set for
// a volume on a remote file system such as SMB
// (https://learn.microsoft.com/openspecs/windows_protocols/ms-fscc/616b66d5-b335-4e1c-8f87-b4a55e8d3e4a).
const (
	fileFsDeviceInformation = 4
	fileRemoteDevice        = 0x10
)

// closeTempBeforeRename keeps the temp open: commitTempInRoot flushes the
// published file through this handle, and the root's handle shares DELETE,
// so the rename's own open of the temp is not refused.
func closeTempBeforeRename(*os.File, string) error { return nil }

// commitTempInRoot replaces name with the synced, still-open temp through
// parent.Rename, parent being the directory both live in, retrying a busy
// refusal, then flushes the published file through tmp and closes it.
// tmpName and name are relative to the caller's root; dest names a failure. Windows has no directory fsync: on NTFS the
// flush after a successful rename persists it ([MS-FSA] 2.1.5.7,
// https://learn.microsoft.com/openspecs/windows_protocols/ms-fsa/). A failed
// replace closes and removes the temp and returns a PhaseRename WriteError
// with no flush, because neither thing a flush could mean there is worth
// reporting (docs/durability.md).
func commitTempInRoot(ctx context.Context, parent *os.Root, tmp *os.File, tmpName, name, dest string, c *cfg) (durable bool, err error) {
	if rnErr := renameWithRetry(ctx, parent, tmpName, name); rnErr != nil {
		if clErr := tmp.Close(); clErr != nil {
			c.logger.Debug("filesafe: temp file close failed", "path", tmpName, "reason", osreason.Reason(clErr))
		}
		removeTempInRoot(parent, tmpName, c.logger)
		return false, tempErr(PhaseRename, dest, rnErr)
	}
	durable = publishDurable(tmp, name, c)
	if clErr := tmp.Close(); clErr != nil {
		c.logger.Debug("filesafe: published file close failed",
			c.nameArgs("path", name, "reason", osreason.Reason(clErr))...)
	}
	return durable, nil
}

// renameWithRetry retries a replace refused by another handle, waiting
// renameRetryDelays between attempts, and wraps the last refusal in
// ErrFileBusy once they run out or ctx ends, its cause reduced, since the
// rename's *os.LinkError names the temp. Any other error returns at once.
func renameWithRetry(ctx context.Context, parent *os.Root, tmpName, name string) error {
	for attempt := 0; ; attempt++ {
		err := rootRename(parent, filepath.Base(tmpName), filepath.Base(name))
		if err == nil || !replaceBusy(err) {
			return err
		}
		if attempt == len(renameRetryDelays) {
			return &NameError{
				name:   new(name),
				Class:  ErrFileBusy,
				Detail: strconv.Itoa(attempt+1) + " attempts",
				cause:  holdCause(ReduceOSError(err)),
			}
		}
		t := time.NewTimer(renameRetryDelays[attempt])
		select {
		case <-ctx.Done():
			t.Stop()
			return &NameError{
				name:   new(name),
				Class:  ErrFileBusy,
				Detail: "the wait for the target ended",
				cause:  holdCause(errors.Join(ctx.Err(), ReduceOSError(err))),
			}
		case <-t.C:
		}
	}
}

// replaceBusy reports a refusal another handle can cause. Access denied is
// one: Go's fallback rename after a refused POSIX rename fails with it while
// the target has an open handle ([MS-FSA] 2.1.5.14.11).
func replaceBusy(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case errSharingViolation, errLockViolation, syscall.ERROR_ACCESS_DENIED:
		return true
	}
	return false
}

// publishDurable flushes the just-published file through f and reports
// whether the write is durable. A failed flush or volume query is logged at
// Warn; a volume durableOn refuses is logged at Info once per volume, since
// every write there reports the same.
func publishDurable(f *os.File, name string, c *cfg) bool {
	if err := f.Sync(); err != nil {
		c.logger.Warn("filesafe: flush after the rename failed; write is not durable",
			c.nameArgs("path", name, "reason", osreason.Reason(err))...)
		return false
	}
	fsName, serial, err := volumeFilesystem(f)
	if err != nil {
		c.logger.Warn("filesafe: filesystem query failed; write is not durable",
			c.nameArgs("path", name, "reason", osreason.Reason(err))...)
		return false
	}
	remote, err := volumeRemote(f)
	if err != nil {
		c.logger.Warn("filesafe: device query failed; write is not durable",
			c.nameArgs("path", name, "reason", osreason.Reason(err))...)
		return false
	}
	if durableOn(fsName, remote) {
		return true
	}
	if _, logged := nonDurableVolumes.LoadOrStore(serial, struct{}{}); !logged {
		c.logger.Info("filesafe: writes on this volume report Durable=false",
			c.nameArgs("path", name, "filesystem", fsName, "remote", remote)...)
	}
	return false
}

// durableOn reports whether a file flush persists the file's rename. Only
// local NTFS documents that it does ([MS-FSA] 2.1.5.7 and its note 80). A
// remote volume reports its server's filesystem name, often NTFS (Samba's
// default fstype), whatever the server's flush persists, so it reports
// false, as do ReFS, FAT and exFAT.
func durableOn(fsName string, remote bool) bool { return !remote && fsName == "NTFS" }

// volumeFilesystem returns the filesystem name and the volume serial number
// of the volume holding f
// (https://learn.microsoft.com/windows/win32/api/fileapi/nf-fileapi-getvolumeinformationbyhandlew).
func volumeFilesystem(f *os.File) (fsName string, serial uint32, err error) {
	if err := procGetVolumeInformationByHandleW.Find(); err != nil {
		return "", 0, err
	}
	var buf [syscall.MAX_PATH + 1]uint16
	ok, _, callErr := procGetVolumeInformationByHandleW.Call(f.Fd(), 0, 0,
		uintptr(unsafe.Pointer(&serial)), 0, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ok == 0 {
		return "", 0, callErr
	}
	return syscall.UTF16ToString(buf[:]), serial, nil
}

// volumeRemote reports whether the volume holding f is on a remote file
// system, a mapped drive included
// (https://learn.microsoft.com/windows-hardware/drivers/ddi/ntifs/nf-ntifs-ntqueryvolumeinformationfile).
func volumeRemote(f *os.File) (bool, error) {
	if err := procNtQueryVolumeInformationFile.Find(); err != nil {
		return false, err
	}
	var iosb struct{ status, information uintptr }
	var info struct{ deviceType, characteristics uint32 }
	r, _, _ := procNtQueryVolumeInformationFile.Call(f.Fd(),
		uintptr(unsafe.Pointer(&iosb)), uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info), fileFsDeviceInformation)
	// An NTSTATUS is 32 bits; the register's upper half is not part of it.
	if status := r & 0xffffffff; status != 0 {
		return false, fmt.Errorf("NtQueryVolumeInformationFile(FileFsDeviceInformation): NTSTATUS %#x", status)
	}
	return info.characteristics&fileRemoteDevice != 0, nil
}

// refuseReadOnlyTarget refuses a target with the read-only attribute (mode
// without 0o200 on Windows), which a replace can never overwrite
// (https://learn.microsoft.com/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_file_rename_information),
// so it fails before a temp exists instead of after the whole retry bound.
func refuseReadOnlyTarget(name string, mode fs.FileMode) error {
	if mode.Perm()&0o200 == 0 {
		return &NameError{name: new(name), Detail: "the target has the read-only attribute", cause: holdCause(fs.ErrPermission)}
	}
	return nil
}

// syncCreatedDirParent is a no-op on Windows, which has no directory sync:
// FlushFileBuffers refuses the read-only handle Go opens on a directory. The
// commit's flush of the published file stands for it on NTFS, and the volume
// check reports any other filesystem's write not durable.
func syncCreatedDirParent(*os.Root, string) error { return nil }
