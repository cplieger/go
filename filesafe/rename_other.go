//go:build !windows

package filesafe

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cplieger/go/filesafe/internal/osreason"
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
func commitTempInRoot(_ context.Context, parent *os.Root, _ *os.File, tmpName, name, dest string, c *cfg) (durable bool, err error) {
	if rnErr := rootRename(parent, filepath.Base(tmpName), filepath.Base(name)); rnErr != nil {
		// The rename can report an error after taking effect: an EIO once the
		// new name is in place, or an NFS replay answering ENOENT after the
		// temp is gone. Remove the temp before flushing parent, so no flush
		// persists an entry a crash would bring back.
		removeTempInRoot(parent, tmpName, c.logger)
		if syncErr := fsyncRootDir(parent, "."); syncErr != nil {
			c.logger.Debug("filesafe: directory fsync after a failed rename", "reason", osreason.Reason(syncErr))
		}
		return false, tempErr(PhaseRename, dest, rnErr)
	}
	if syncErr := fsyncRootDir(parent, "."); syncErr != nil {
		c.logger.Warn("filesafe: parent-directory fsync failed; write is not durable",
			c.nameArgs("path", name, "reason", osreason.Reason(syncErr))...)
		return false, nil
	}
	return true, nil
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
