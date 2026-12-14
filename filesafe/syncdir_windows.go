package filesafe

import (
	"log/slog"
	"os"
	"syscall"
)

// reparseRefusal refuses a directory that is still a reparse point once the
// symlink check has passed: a junction, a volume mount point or any other
// reparse directory that is not a name surrogate wears ModeDir, since
// os.Lstat reports ModeIrregular only for a surrogate
// (os/types_windows.go). Flushing one would acknowledge whatever it
// redirects to rather than the name's own directory (docs/durability.md).
func reparseRefusal(name string, fi os.FileInfo) error {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok || d.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return nil
	}
	return notDirectory(name, fi.Mode())
}

// syncDirPath flushes nothing: Windows has no directory sync
// (docs/durability.md), so the call reports a non-durable result rather than
// an error, for the same reason an atomic write there reports Durable false
// instead of refusing. It still refuses a target that is not a directory, or
// a symlink, so the refusal contract is the same as on unix. The directory is
// left exactly as it was.
func syncDirPath(clean string, logger *slog.Logger) (bool, error) {
	if _, err := checkSyncDirTarget(clean, os.Lstat); err != nil {
		return false, err
	}
	noDirSync(logger)
	return false, nil
}

// syncDirInRoot flushes nothing, for syncDirPath's reason, after the same
// non-directory and final-symlink refusal.
func syncDirInRoot(root *os.Root, clean string, logger *slog.Logger) (bool, error) {
	if _, err := checkSyncDirTarget(clean, root.Lstat); err != nil {
		return false, err
	}
	noDirSync(logger, "dir", clean)
	return false, nil
}

// noDirSync logs, once per call, that this platform flushes no directory, so
// a caller reading Durable can find the reason in its own log. args name the
// directory only by its root-relative name.
func noDirSync(logger *slog.Logger, args ...any) {
	logger.Info("filesafe: no directory sync on this platform, so the directory was not flushed", args...)
}
