//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
)

// syncDirFile fsyncs an open directory. It is a package var so a test can
// record which directory was flushed and inject a failure.
var syncDirFile = func(d *os.File) error { return d.Sync() }

// reparseRefusal refuses nothing here: a reparse point is a Windows object,
// and a symlink is already refused.
func reparseRefusal(string, os.FileInfo) error { return nil }

// occupantPlanted is the detail of a refusal earned after the check passed.
const occupantPlanted = "the name's occupant changed while it was being opened"

// occupantGone is that detail where the name stopped resolving altogether.
const occupantGone = "the name stopped resolving while it was being opened"

// occupantReplaced is that detail where another directory holds the name.
const occupantReplaced = "the directory at the name was replaced while it was being opened"

// syncDirRefusal classifies a sync target's failed open from what the name
// holds now: a planted link or other non-directory earns its own class and
// ErrRaced, a name that stopped resolving, another directory at the name and
// an open that met a change already gone again are ErrRaced, and any other
// failure comes back as it is, so a caller retrying on ErrRaced cannot loop
// on a refusal no retry cures. Both forms call this one function, differing
// only in lstat, so one event earns one class and one ErrRaced in either.
// The cause is the open's own error; docs/durability.md has the leaf open.
func syncDirRefusal(name string, before os.FileInfo, lstat func(string) (os.FileInfo, error), err error) error {
	now, lerr := lstat(name)
	switch {
	case lerr != nil:
		if !nameStoppedResolving(lerr) {
			return err
		}
		return racedName(name, occupantGone, err)
	case now.Mode()&os.ModeSymlink != 0:
		return &NameError{
			name:   new(name),
			Class:  ErrSymlinkTarget,
			Detail: occupantPlanted,
			cause:  holdCause(errors.Join(ErrRaced, err)),
		}
	case !now.IsDir():
		return &NameError{
			name:   new(name),
			Class:  notDirectory(name, now.Mode()),
			Detail: occupantPlanted,
			cause:  holdCause(errors.Join(ErrRaced, err)),
		}
	case !os.SameFile(before, now):
		return racedName(name, occupantReplaced, err)
	// The name resolved before the open and resolves to the same directory
	// now, so an open that found nothing, a link loop or a non-directory
	// component met an occupant that is already gone again.
	case errors.Is(err, fs.ErrNotExist) || nameChangedUnderOpen(err):
		return racedName(name, occupantPlanted, err)
	default:
		return err
	}
}

// racedName is a refusal earned by a name that changed while it was being
// opened, keeping the open's own error as the cause.
func racedName(name, detail string, err error) error {
	return &NameError{name: new(name), Class: ErrRaced, Detail: detail, cause: holdCause(err)}
}

// syncDirPath flushes the absolute clean directory through a descriptor the
// kernel opened without following a symlink at the final component, confirmed
// against the directory the check inspected: these forms pin no ancestor, so a
// real directory moved into the name while it is being opened would otherwise
// be flushed and reported as the named one's durability. The sync is real on
// every unix, so a nil error means this directory's entries reached the
// filesystem.
func syncDirPath(clean string, _ *slog.Logger) (bool, error) {
	before, err := checkSyncDirTarget(clean, os.Lstat)
	if err != nil {
		return false, err
	}
	if pinOpenHook != nil {
		pinOpenHook(clean)
	}
	d, err := openDirNoFollow(clean)
	if err != nil {
		return false, syncDirRefusal(clean, before, os.Lstat, err)
	}
	defer func() { _ = d.Close() }()
	opened, err := d.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(before, opened) {
		return false, racedName(clean, occupantReplaced, nil)
	}
	if err := syncDirFile(d); err != nil {
		return false, err
	}
	return true, nil
}

// syncDirInRoot flushes the clean relative name inside root, through a
// descriptor confirmed to be the directory the lookup found at that name.
// The descriptor's name is this package's join with root.Name(), so its
// causes are reduced.
func syncDirInRoot(root *os.Root, clean string, _ *slog.Logger) (bool, error) {
	d, err := openSyncDirInRoot(root, clean)
	if err != nil {
		return false, err
	}
	defer func() { _ = d.Close() }()
	if err := syncDirFile(d); err != nil {
		return false, derivedErr(clean, "sync the directory", err)
	}
	return true, nil
}

// openSyncDirInRoot opens the directory to flush. "." is root's own
// directory: openat(fd, ".") resolves no name, so there is no leaf to refuse.
// For any other name the check runs first, so a stable symlink or
// non-directory keeps its own vocabulary, and a refusal after it is a name
// that changed, which syncDirRefusal classes for both forms alike.
// docs/durability.md has how each platform opens the leaf.
func openSyncDirInRoot(root *os.Root, clean string) (*os.File, error) {
	if clean == "." {
		return openDirInRoot(root, ".")
	}
	before, err := checkSyncDirTarget(clean, root.Lstat)
	if err != nil {
		return nil, err
	}
	if pinOpenHook != nil {
		pinOpenHook(clean)
	}
	d, err := openSyncDirLeafInRoot(root, clean)
	if err != nil {
		return nil, syncDirRefusal(clean, before, root.Lstat, err)
	}
	opened, err := d.Stat()
	if err != nil {
		_ = d.Close()
		return nil, derivedErr(clean, "stat the opened directory", err)
	}
	if !os.SameFile(before, opened) {
		_ = d.Close()
		return nil, racedName(clean, occupantReplaced, nil)
	}
	return d, nil
}
