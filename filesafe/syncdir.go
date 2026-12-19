package filesafe

import (
	"fmt"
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
