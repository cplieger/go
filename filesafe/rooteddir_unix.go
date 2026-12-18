//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// rootedDir is the directory a rooted directory form judges: the leaf, open
// read-only, the lstat it matched, and the pin on its parent that the final
// lookups and an ensure's sync go through. For "." the leaf is root's own
// directory and there is no pin.
type rootedDir struct {
	root    *os.Root
	pin     *dirPin
	f       *os.File
	leaf    os.FileInfo
	clean   string
	created bool
}

// openRootedDir opens clean, validated by validateRootDirName, inside root for
// a rooted directory form, creating the leaf at 0700 through the pin when
// ensure is set and it is absent. Any name but "." pins its resolved parent
// once, so the create, the leaf's lstat and open, and the sync address one
// directory.
func openRootedDir(root *os.Root, clean string, ensure bool) (*rootedDir, error) {
	if clean == "." {
		return openRootDot(root)
	}
	pin, err := pinLeafParent(root, clean, ensure)
	if err != nil {
		return nil, err
	}
	d := &rootedDir{root: root, clean: clean, pin: pin}
	if err := d.openLeaf(ensure); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

// openRootDot opens root's own directory. A refused open is classified by a
// lookup on root's handle, never on root.Name(), which can name another
// directory by then; that lookup fails too once root lost search.
func openRootDot(root *os.Root) (*rootedDir, error) {
	f, err := openDirInRoot(root, ".")
	if err != nil {
		if fi, lerr := root.Lstat("."); lerr == nil {
			return nil, foreignDirErr(err, fi, ".")
		}
		return nil, err
	}
	return &rootedDir{f: f}, nil
}

// openLeaf creates the leaf when ensure is set, then opens it through the pin
// and requires the open to reach the directory its lstat saw, so no verdict
// and no 0700 set lands on another object. The lstat's handle is held until
// that compare, so its inode number cannot be reused in between.
func (d *rootedDir) openLeaf(ensure bool) error {
	base := filepath.Base(d.clean)
	if ensure {
		created, err := d.pin.mkdir(base, d.clean)
		if err != nil {
			return err
		}
		d.created = created
		if created && privateDirCreatedHook != nil {
			privateDirCreatedHook(d.clean)
		}
	}
	before, release, err := d.pin.holdLeaf(base, d.clean)
	if err != nil {
		if d.created && nameStoppedResolving(err) {
			return &NameError{name: new(d.clean), Class: ErrRaced, cause: holdCause(err)}
		}
		return err
	}
	defer release()
	lookup := func() (os.FileInfo, error) { return d.pin.lstat(base, d.clean) }
	switch {
	case before.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(d.clean), Class: ErrSymlinkTarget}
	case !before.IsDir():
		return notDirectory(d.clean, before.Mode())
	}
	if pinOpenHook != nil {
		pinOpenHook(d.clean)
	}
	f, err := d.pin.openDir(base, d.clean)
	if err != nil {
		return refusedLeafOpen(lookup, d.clean, before, err)
	}
	fi, err := f.Stat()
	switch {
	case err != nil:
		err = descriptorErr(d.clean, "stat the opened directory", err)
	case !os.SameFile(before, fi):
		err = &NameError{name: new(d.clean), Class: ErrRaced}
	}
	if err != nil {
		_ = f.Close()
		return err
	}
	d.f, d.leaf = f, before
	return nil
}

// refusedLeafOpen classifies a failed open of a leaf the lstat proved a
// directory by a lookup after it: a denied open of that same directory is
// foreignDirErr's answer, a leaf that changed is ErrRaced, and any other
// failure racedLookup's.
func refusedLeafOpen(lookup func() (os.FileInfo, error), name string, before os.FileInfo, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return racedLookup(lookup, name, before, err)
	}
	now, lerr := lookup()
	switch {
	case lerr != nil:
		return err
	case !os.SameFile(before, now):
		return &NameError{name: new(name), Class: ErrRaced, cause: holdCause(err)}
	}
	return foreignDirErr(err, now, name)
}

// confirm looks the name up again before a pass is returned, since a pass
// speaks for the name: from root through a fresh parent, which must be the
// pinned one (so the synced parent holds the leaf) and must hold the opened
// directory at the name. Any other observation is ErrRaced.
func (d *rootedDir) confirm() error {
	if d.pin == nil {
		return nil
	}
	parent, now, err := lookupInRoot(d.root, d.clean)
	if err != nil && !nameStoppedResolving(err) {
		return err
	}
	if err != nil || !os.SameFile(d.pin.fi, parent) || !os.SameFile(d.leaf, now) {
		return &NameError{name: new(d.clean), Class: ErrRaced, cause: holdCause(err)}
	}
	return nil
}

// sync names every failure ErrParentNotSynced: the pin was opened readable
// before any create, so no failure here is an unreadable parent. The cause is
// reduced, since the pin's name is this package's spelling.
func (d *rootedDir) sync() error {
	if d.pin == nil {
		return nil
	}
	if err := d.pin.sync(); err != nil {
		return notSyncedErr(filepath.Dir(d.clean), d.created, ReduceOSError(err))
	}
	return nil
}

// leafPathErr renames a leaf operation's *fs.PathError from the base the pin
// saw to the whole name the caller gave.
func leafPathErr(err error, clean string) error {
	if pErr, ok := errors.AsType[*fs.PathError](err); ok {
		return &fs.PathError{Op: pErr.Op, Path: clean, Err: pErr.Err}
	}
	return err
}

func (d *rootedDir) close() {
	if d.f != nil {
		_ = d.f.Close()
	}
	if d.pin != nil {
		d.pin.close()
	}
}
