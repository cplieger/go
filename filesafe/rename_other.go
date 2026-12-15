//go:build !windows

package filesafe

import (
	"context"
	"io/fs"
	"os"

	"github.com/cplieger/go/filesafe/internal/osreason"
)

// closeTempBeforeRename closes the synced temp while the old target is still
// in place, so a close failure fails the write as PhaseTempClose.
func closeTempBeforeRename(tmp *os.File, dest string) error {
	if err := tmp.Close(); err != nil {
		return &WriteError{Phase: PhaseTempClose, name: new(dest), cause: holdCause(err)}
	}
	return nil
}

// commitTempInRoot renames the synced, closed temp to name inside root, then
// fsyncs dir. A failed rename removes the temp, then flushes dir, and returns
// a PhaseRename WriteError. Once the rename succeeds the data is at name; a
// failed directory fsync is logged at Warn and gives durable=false with a nil
// error.
func commitTempInRoot(_ context.Context, root *os.Root, _ *os.File, tmpName, name, dir string, c *cfg) (durable bool, err error) {
	if rnErr := rootRename(root, tmpName, name); rnErr != nil {
		// The rename can report an error after taking effect: an EIO once the
		// new name is in place, or an NFS replay answering ENOENT after the
		// temp is gone. Remove the temp before flushing dir, so no flush
		// persists an entry a crash would bring back.
		removeTempInRoot(root, tmpName, c.logger)
		if syncErr := fsyncRootDir(root, dir); syncErr != nil {
			c.logger.Debug("filesafe: directory fsync after a failed rename", "reason", osreason.Reason(syncErr))
		}
		return false, &WriteError{Phase: PhaseRename, name: new(destName(root, name)), cause: holdCause(rnErr)}
	}
	if syncErr := fsyncRootDir(root, dir); syncErr != nil {
		c.logger.Warn("filesafe: parent-directory fsync failed; write is not durable",
			c.nameArgs("path", name, "reason", osreason.Reason(syncErr))...)
		return false, nil
	}
	return true, nil
}

// refuseReadOnlyTarget accepts every mode: rename(2) replaces a target
// whatever its permission bits.
func refuseReadOnlyTarget(string, fs.FileMode) error { return nil }

// syncCreatedDirParent fsyncs dir inside root, so a directory created in it
// survives a crash with its entry.
func syncCreatedDirParent(root *os.Root, dir string) error { return fsyncRootDir(root, dir) }
