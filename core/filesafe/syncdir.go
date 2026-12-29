package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// SyncDirResult reports the outcome of one SyncDir or SyncDirInRoot call, and
// only beside a nil error: a non-nil error means the call could not confirm
// durability and carries no verdict.
type SyncDirResult struct {
	// Path is the directory the flush was asked for: the cleaned absolute
	// path, or root.Name() joined with the cleaned name for SyncDirInRoot.
	Path string
	// Durable reports that this directory's own entries were synchronized,
	// as far as the backing filesystem's persistence reaches: a tmpfs holds
	// them in RAM whatever the call returns. It covers neither file contents
	// nor any ancestor directory. It is false with a nil error only where the
	// platform has no directory sync; a failed sync is an error, leaving
	// durability unknown. See docs/durability.md.
	Durable bool
}

// SyncDir flushes dir's own entries, so a create, rename or removal already
// made in it survives a power loss, as far as the filesystem's persistence
// reaches (SyncDirResult.Durable, docs/durability.md). It flushes dir alone,
// never an ancestor, and reads, changes and creates nothing in it. dir must
// be absolute, clean and NUL-free (ErrEmptyPath, ErrUnsafePath); a
// non-directory is ErrNotDirectory and a final symlink ErrSymlinkTarget,
// before any flush and on every platform. An occupant planted at the name
// after that check carries its own class and ErrRaced both, a retry's cure.
func SyncDir(dir string, opts ...SyncDirOption) (SyncDirResult, error) {
	c := buildSyncDirCfg(opts)
	clean, err := validateAbsClean(dir)
	if err != nil {
		return SyncDirResult{}, err
	}
	durable, err := syncDirPath(clean, c.logger)
	if err != nil {
		return SyncDirResult{}, nameOSErr(clean, "sync the directory", err)
	}
	return SyncDirResult{Path: clean, Durable: durable}, nil
}

// SyncDirInRoot is SyncDir for name inside root, where "." flushes root's own
// directory. A relative, NUL-free name is required (ErrEmptyPath,
// ErrUnsafePath) and a nil root is ErrUnsafePath. The refusals, the planted
// occupant's pair and the identity confirm are SyncDir's, so a real directory
// moved into the name while it is being opened is ErrRaced; an in-root
// symlinked ancestor resolves, as it does for the *InRoot writes.
func SyncDirInRoot(root *os.Root, name string, opts ...SyncDirOption) (SyncDirResult, error) {
	c := buildSyncDirCfg(opts)
	if root == nil {
		return SyncDirResult{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return SyncDirResult{}, err
	}
	durable, err := syncDirInRoot(root, clean, c.logger)
	if err != nil {
		return SyncDirResult{}, nameOSErr(clean, "sync the directory", err)
	}
	return SyncDirResult{Path: filepath.Join(root.Name(), clean), Durable: durable}, nil
}

// checkSyncDirTarget refuses a sync target that is not a real directory
// before any flush, so the refusal is the package's own on every platform:
// ErrSymlinkTarget for a final symlink and ErrNotDirectory otherwise,
// a Windows reparse directory included. stat is os.Lstat for an absolute path
// or root.Lstat for a name inside a root. It returns what it inspected, so
// the caller can confirm the descriptor it then opens is that directory.
func checkSyncDirTarget(name string, stat func(string) (os.FileInfo, error)) (os.FileInfo, error) {
	fi, err := stat(name)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, &NameError{name: new(name), Class: ErrSymlinkTarget}
	}
	if err := reparseRefusal(name, fi); err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, notDirectory(name, fi.Mode())
	}
	return fi, nil
}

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
		return plantedOccupant(name, ErrSymlinkTarget, err)
	case !now.IsDir():
		return plantedOccupant(name, notDirectory(name, now.Mode()), err)
	case !os.SameFile(before, now):
		return racedName(name, occupantReplaced, err)
	// The name resolved before the open and resolves to the same directory
	// now, so an open that found nothing, a link loop, a non-directory
	// component or os.Root's own refusal of a link met an occupant that is
	// already gone again.
	case errors.Is(err, fs.ErrNotExist) || nameChangedUnderOpen(err) || rootOwnRefusal(err):
		return racedName(name, occupantPlanted, err)
	default:
		return err
	}
}

// plantedOccupant is the refusal of an occupant planted at the name after the
// check: its own class, and ErrRaced, a retry's cure, with err as the cause.
func plantedOccupant(name string, class, err error) error {
	return &NameError{name: new(name), Class: class, Detail: occupantPlanted, cause: holdCause(errors.Join(ErrRaced, err))}
}

// racedName is a refusal earned by a name that changed while it was being
// opened, keeping the open's own error as the cause.
func racedName(name, detail string, err error) error {
	return &NameError{name: new(name), Class: ErrRaced, Detail: detail, cause: holdCause(err)}
}

// syncDirPath flushes the absolute clean directory through a descriptor
// opened in its parent, opened once, and confirmed against the directory the
// check found there (openSyncDirAt), so a directory moved into the name or
// above it meanwhile is never the one flushed and reported as durable. The
// sync is real on every unix, so a nil error means this directory's entries
// reached the filesystem.
func syncDirPath(clean string, _ *slog.Logger) (bool, error) {
	parent, base, err := openLeafParent(clean)
	if err != nil {
		return false, derivedErr(clean, "sync the directory", err)
	}
	defer parent.close()
	d, err := openSyncDirAt(parent, base, clean, clean)
	if err != nil {
		return false, err
	}
	defer func() { _ = d.Close() }()
	if err := syncDirFile(d); err != nil {
		return false, leafPathErr(err, clean)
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
// Any other name is opened in its parent, opened once (openSyncDirAt).
func openSyncDirInRoot(root *os.Root, clean string) (*os.File, error) {
	if clean == "." {
		return openDirInRoot(root, ".")
	}
	parent, base, err := openLeafParentInRoot(root, clean)
	if err != nil {
		return nil, ReduceOSError(err) // the parent is a name this package derived
	}
	defer parent.close()
	return openSyncDirAt(parent, base, clean, filepath.Join(root.Name(), clean))
}

// openSyncDirAt opens the directory at base in parent for a flush. The check
// runs first, through the same parent, so a stable symlink or non-directory
// keeps its own vocabulary, and a refused open after it is classed by what the
// name holds then (syncDirRefusal). Where the open can follow a link, a link
// the look after it sees at the name is refused before the identity compare,
// which then requires the directory the check found. name is what errors
// report, display the handle's Name.
func openSyncDirAt(parent leafParent, base, name, display string) (*os.File, error) {
	lstat := func(string) (os.FileInfo, error) {
		fi, err := parent.lstat(base)
		return fi, leafPathErr(err, name)
	}
	before, err := checkSyncDirTarget(name, lstat)
	if err != nil {
		return nil, err
	}
	if pinOpenHook != nil {
		pinOpenHook(name)
	}
	d, err := parent.openSyncDir(base, display)
	if err != nil {
		return nil, syncDirRefusal(name, before, lstat, leafPathErr(err, name))
	}
	opened, err := d.Stat()
	if err != nil {
		_ = d.Close()
		return nil, derivedErr(name, "stat the opened directory", err)
	}
	if parent.followsLinks() {
		if now, lerr := lstat(name); lerr == nil && now.Mode()&os.ModeSymlink != 0 {
			_ = d.Close()
			return nil, plantedOccupant(name, ErrSymlinkTarget, nil)
		}
	}
	if !os.SameFile(before, opened) {
		_ = d.Close()
		return nil, racedName(name, occupantReplaced, nil)
	}
	return d, nil
}
