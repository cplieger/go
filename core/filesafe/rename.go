package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cplieger/go/core/slogx"
)

// closeTempBeforeRename closes the synced temp while the old target is still
// in place, so a close failure fails the write as PhaseTempClose.
func closeTempBeforeRename(tmp *os.File, dest string) error {
	if err := tmp.Close(); err != nil {
		return tempErr(PhaseTempClose, dest, err)
	}
	return nil
}

// commitTempInRoot renames the synced, closed temp to name inside parent,
// the directory both live in, then fsyncs parent. tmpName and name are
// relative to the caller's root and name the logs; dest names a failure. A
// failed rename removes the temp, then flushes parent, and returns a
// PhaseRename WriteError. Once the rename succeeds the data is at name; a
// failed directory fsync is logged at Warn and gives durable=false with a nil
// error. The rename's *os.LinkError names the temp, so its cause is reduced.
// With WithExpected another file at name is left alone, and the temp goes.
func commitTempInRoot(_ context.Context, parent *os.Root, _ *os.File, tmpName, name, dest string, c *cfg) (durable bool, err error) {
	if c.placeNew(parent, tmpName, filepath.Base(name)) {
		return c.synced(parent, name), nil
	}
	if seenErr := c.stillExpected(parent, filepath.Base(name), dest); seenErr != nil {
		removeTempInRoot(parent, tmpName, c.logger)
		return false, seenErr
	}
	if rnErr := rootRename(parent, filepath.Base(tmpName), filepath.Base(name)); rnErr != nil {
		// The rename can report an error after taking effect: an EIO once the
		// new name is in place, or an NFS replay answering ENOENT after the
		// temp is gone. Remove the temp before flushing parent, so no flush
		// persists an entry a crash would bring back.
		removeTempInRoot(parent, tmpName, c.logger)
		if syncErr := fsyncRootDir(parent, "."); syncErr != nil {
			c.logger.Debug("filesafe.rename.sync_failed", "reason", slogx.Reason(syncErr))
		}
		return false, tempErr(PhaseRename, dest, rnErr)
	}
	return c.synced(parent, name), nil
}

// synced flushes parent after a write has its name, and reports whether that is on the disk.
func (c *cfg) synced(parent *os.Root, name string) bool {
	syncErr := fsyncRootDir(parent, ".")
	if syncErr != nil {
		c.logger.Warn("filesafe.write.sync_failed",
			c.nameArgs("path", name, "detail", "the file is written, but a power cut now can undo it", "reason", slogx.Reason(syncErr))...)
	}
	return syncErr == nil
}

// placeNew gives the temp its name where WithExpected says that nothing may be there, and
// reports whether it did: a link refuses a taken name in one step, so no file is ever replaced.
// Where it is refused, or the filesystem has no hard links, the look before a rename decides.
func (c *cfg) placeNew(parent *os.Root, tmpName, name string) bool {
	if !c.expectSet || c.expect != nil || rootLink(parent, filepath.Base(tmpName), name) != nil {
		return false
	}
	removeTempInRoot(parent, tmpName, c.logger)
	return true
}

// rootLink is a package var so a test can be a filesystem without hard links.
var rootLink = (*os.Root).Link

// stillExpected answers nil while name, an entry of parent, is the file WithExpected named. It
// opens the file, where an Lstat would do on a local disk: an NFS client can answer that from
// what it saw seconds ago, and asks its server at an open of a file it knows (nfs(5),
// "close-to-open").
func (c *cfg) stillExpected(parent *os.Root, name, dest string) error {
	if !c.expectSet {
		return nil
	}
	var at os.FileInfo
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer f.Close()
		at, err = f.Stat()
	}
	var failed error // the look itself, such as for want of a descriptor
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		failed = err
		at, err = parent.Lstat(name)
	}
	gone := errors.Is(err, fs.ErrNotExist)
	switch same := gone && c.expect == nil || err == nil && c.expect != nil && unchanged(at, c.expect); {
	case same && failed != nil:
		return &NameError{name: new(dest), Detail: "look at the name before the rename", cause: holdCause(ReduceOSError(failed))}
	case same:
		return nil
	}
	return raced(dest, err)
}

func raced(dest string, err error) error {
	return &NameError{name: new(dest), Class: ErrRaced, Detail: "the name holds another file than the one to replace", cause: holdCause(ReduceOSError(err))}
}

// unchanged reports that a and b are one file with nothing written to it between them. The
// time of the last change of any kind would tell a chmod as well, but a network drive can
// move it by itself, and a file that is the same has to count as the same.
func unchanged(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// refuseReadOnlyTarget accepts every mode: rename(2) replaces a target
// whatever its permission bits.
func refuseReadOnlyTarget(string, fs.FileMode) error { return nil }

// fsyncRootDir fsyncs a directory inside root, the write's own calls passing
// the directory's root and ".", so a prior rename survives a crash. It is a
// package var so tests can inject a failure; the flush is syncDirFile's.
var fsyncRootDir = func(root *os.Root, dir string) error {
	d, err := openDirInRoot(root, dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncDirFile(d)
}

// syncCreatedDirParent fsyncs dir inside root, so a directory created in it
// survives a crash with its entry.
func syncCreatedDirParent(root *os.Root, dir string) error { return fsyncRootDir(root, dir) }
