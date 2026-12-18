//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// rootedDir is the directory a rooted directory form judges: the leaf, open
// read-only, the lstat it matched, and the pin on its parent that an ensure's
// create and sync go through and the final lookup compares. For "." the leaf
// is root's own directory and there is no pin.
type rootedDir struct {
	root    *os.Root
	pin     *dirPin
	f       *os.File
	leaf    os.FileInfo
	clean   string
	created bool
}

// confirmPinHook, when set by a test, runs in confirm after the fresh parent
// is pinned and compared and before the leaf is looked up through it.
var confirmPinHook func(name string)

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
	return &rootedDir{f: f, clean: "."}, nil
}

// openLeaf opens the leaf through the pin and requires the open to reach the
// object its lstat saw, so no verdict and no 0700 set lands on another
// object. On Linux the lstat's handle stays open until that compare, so its
// inode number cannot be reused in between; elsewhere the compare is of two
// samples of the number.
func (d *rootedDir) openLeaf(ensure bool) error {
	base := filepath.Base(d.clean)
	before, release, err := d.holdSeenLeaf(base, ensure)
	if err != nil {
		return err
	}
	defer release()
	if pinOpenHook != nil {
		pinOpenHook(d.clean)
	}
	f, err := d.pin.openDir(base, d.clean)
	if err != nil {
		return d.refusedOpen(base, before, err)
	}
	fi, err := f.Stat()
	switch {
	case err != nil:
		err = descriptorErr(d.clean, "stat the opened directory", err)
	case !os.SameFile(before, fi):
		err = d.raced(nil)
	}
	if err != nil {
		_ = f.Close()
		return err
	}
	d.f, d.leaf = f, before
	return nil
}

// holdSeenLeaf creates the leaf at 0700 when ensure is set and it is absent,
// then lstats it through the pin, holding the lstat's handle on Linux. A leaf
// the mkdir found or made that the lstat finds gone, or that it made and the
// lstat finds no directory, was replaced: ErrRaced, holding what was seen.
func (d *rootedDir) holdSeenLeaf(base string, ensure bool) (fi os.FileInfo, release func(), err error) {
	if ensure {
		var created bool
		if created, err = d.pin.mkdir(base, d.clean); err != nil {
			return nil, nil, err
		}
		d.created = created
		if created && privateDirCreatedHook != nil {
			privateDirCreatedHook(d.clean)
		}
	}
	if fi, release, err = d.pin.holdLeaf(base, d.clean); err != nil {
		if ensure && nameStoppedResolving(err) {
			err = d.raced(err)
		}
		return nil, nil, err
	}
	if err = leafTypeErr(d.clean, fi); err != nil {
		release()
		if d.created {
			err = d.raced(err)
		}
		return nil, nil, err
	}
	return fi, release, nil
}

// leafTypeErr refuses a leaf whose lstat shows a link or a non-directory.
func leafTypeErr(name string, fi os.FileInfo) error {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(name), Class: ErrSymlinkTarget}
	case !fi.IsDir():
		return notDirectory(name, fi.Mode())
	}
	return nil
}

// refusedOpen classifies a failed open of the leaf the lstat proved a
// directory. A name that no longer resolves at the open, or that a lookup
// after a denied open finds gone or another object, changed during the call:
// ErrRaced. A denied open of that same directory is foreignDirErr's answer,
// and any other failure racedLookup's.
func (d *rootedDir) refusedOpen(base string, before os.FileInfo, err error) error {
	lookup := func() (os.FileInfo, error) { return d.pin.lstat(base, d.clean) }
	switch {
	case nameStoppedResolving(err):
		return d.raced(err)
	case !errors.Is(err, fs.ErrPermission):
		return racedLookup(lookup, d.clean, before, err)
	}
	now, lerr := lookup()
	switch {
	case lerr != nil && nameStoppedResolving(lerr), lerr == nil && !os.SameFile(before, now):
		return d.raced(err)
	case lerr != nil:
		return err
	}
	return foreignDirErr(err, now, d.clean)
}

// confirm looks the name up again before a pass is returned, since a pass
// speaks for the name: it pins the parent afresh from root, which must be the
// pinned parent (so the synced parent holds the leaf), and looks the leaf up
// through that fresh pin, which must find the opened directory. Any other
// observation is ErrRaced. "." is judged on root's own handle and is not
// looked up again.
func (d *rootedDir) confirm() error {
	if d.pin == nil {
		return nil
	}
	var now os.FileInfo
	fresh, err := pinLeafParent(d.root, d.clean, false)
	if err == nil {
		defer fresh.close()
		if !os.SameFile(d.pin.fi, fresh.fi) {
			return d.raced(nil)
		}
		if confirmPinHook != nil {
			confirmPinHook(d.clean)
		}
		now, err = fresh.lstat(filepath.Base(d.clean), d.clean)
	}
	switch {
	case err != nil && nameStoppedResolving(err), err == nil && !os.SameFile(d.leaf, now):
		return d.raced(err)
	}
	return err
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

// verdictErr names a failure judging the opened leaf by the caller's name. The
// Linux leaf's descriptor carries that name, so its causes stay whole; every
// other leaf's, and root's own, carries this package's join with
// root.Name(), so a cause it names is reduced, and EnforceMode's error, named
// by that join, is named again.
func (d *rootedDir) verdictErr(err error) error {
	if err == nil || d.f.Name() == d.clean {
		return err
	}
	if ne, ok := err.(*NameError); ok && ne.Name() != d.clean {
		return &NameError{name: new(d.clean), Class: ne.Class, Detail: ne.Detail, cause: holdCause(ReduceOSError(ne.cause.unwrap()))}
	}
	return descriptorErr(d.clean, "judge the opened directory", err)
}

// raced is ErrRaced for the leaf, holding what was seen.
func (d *rootedDir) raced(cause error) error {
	return &NameError{name: new(d.clean), Class: ErrRaced, cause: holdCause(cause)}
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
