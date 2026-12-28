package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// dirPin is a rooted directory form's descriptor on its name's resolved
// parent: O_PATH for a check, which then needs only search there, as the
// absolute forms do, and for an ensure, which fsyncs it, read-only and opened
// through root, that parent opened as a root, so an unreadable parent is
// refused before any create and a created leaf's identity is read with no new
// descriptor (entry).
type dirPin struct {
	f    *os.File
	fi   os.FileInfo
	root *os.Root
}

// pinLeafParent pins rel's resolved parent inside root; errors name clean.
func pinLeafParent(root *os.Root, rel, clean string, readable bool) (*dirPin, error) {
	p := &dirPin{}
	var err error
	if !readable {
		p.f, err = openDirPathInRoot(root, filepath.Dir(rel))
	} else if p.root, err = root.OpenRoot(childDirOpenName(filepath.Dir(rel))); err == nil {
		p.f, err = openDirInRoot(p.root, ".")
	}
	if err != nil {
		p.close()
		return nil, leafPathErr(err, clean)
	}
	if p.fi, err = p.f.Stat(); err != nil {
		p.close()
		return nil, derivedErr(clean, "stat the parent", err)
	}
	return p, nil
}

func (p *dirPin) close() {
	if p.f != nil {
		_ = p.f.Close()
	}
	if p.root != nil {
		_ = p.root.Close()
	}
}

// entry reads base inside an ensure's pin without following a link, through
// its root, which takes no new descriptor.
func (p *dirPin) entry(base, clean string) (os.FileInfo, error) {
	fi, err := p.root.Lstat(base)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return fi, nil
}

func (p *dirPin) lstat(base, clean string) (os.FileInfo, error) {
	fi, release, err := lstatLeafAt(p.f, base, clean)
	if err != nil {
		return nil, err
	}
	release()
	return fi, nil
}

func (p *dirPin) holdLeaf(base, clean string) (fi os.FileInfo, release func(), err error) {
	return lstatLeafAt(p.f, base, clean)
}

func (p *dirPin) openDir(base, clean string) (*os.File, error) {
	f, err := openLeafAt(p.f, base, clean, os.O_RDONLY|syscall.O_DIRECTORY)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return f, nil
}

func (p *dirPin) mkdir(base, clean string) (bool, error) {
	conn, err := p.f.SyscallConn()
	if err != nil {
		return false, err
	}
	var mkErr error
	if err := conn.Control(func(fd uintptr) {
		mkErr = syscall.Mkdirat(int(fd), base, uint32(privateDirMode))
	}); err != nil {
		return false, err
	}
	switch {
	case mkErr == nil:
		return true, nil
	case errors.Is(mkErr, syscall.EEXIST):
		return false, nil
	}
	return false, &fs.PathError{Op: "mkdirat", Path: clean, Err: mkErr}
}

func (p *dirPin) sync() error { return syncDirFile(p.f) }

// removeCreated removes base, the leaf this call created as want saw it,
// through an ensure's pin (removeCreated): compared through its root and
// removed directory-only on its descriptor, neither taking a new descriptor.
func (p *dirPin) removeCreated(base string, want os.FileInfo, refused error) error {
	return removeCreated(func() (os.FileInfo, error) { return p.root.Lstat(base) },
		func() error { return unlinkDirAt(p.f, base) }, want, refused)
}

// lstatLeafAt stats base inside dir without following a link, through an
// O_PATH open with O_NOFOLLOW, which is the entry itself, a link included,
// and needs only search on dir. release closes that handle.
func lstatLeafAt(dir *os.File, base, clean string) (fi os.FileInfo, release func(), err error) {
	f, err := openLeafAt(dir, base, clean, oPath)
	if err != nil {
		return nil, nil, leafPathErr(err, clean)
	}
	if fi, err = f.Stat(); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return fi, func() { _ = f.Close() }, nil
}

// rootedDir is the directory a rooted directory form judges: the leaf, open
// read-only, the lstat it matched, the identity a create made (made), and the
// pin on its parent that an ensure's create, sync and rollback go through and
// the final lookup compares. For "." the leaf is root's own directory and
// there is no pin. rel is the leaf's name inside root and clean the name
// errors give: EnsurePrivateDir's root is the leaf's parent and its errors
// name the caller's absolute path. owner is the uid a found leaf must have.
type rootedDir struct {
	root    *os.Root
	pin     *dirPin
	f       *os.File
	leaf    os.FileInfo
	made    os.FileInfo
	rel     string
	clean   string
	owner   int64
	created bool
}

// confirmPinHook, when set by a test, runs in confirm after the fresh parent
// is pinned and compared and before the leaf is looked up through it;
// leafMadeHook runs in createLeaf after the made lookup, and holdHook before the
// judged directory is opened as a root.
var confirmPinHook, leafMadeHook, holdHook func(name string)

// leafCreate is what judgeRootedDir does about an absent leaf: checkOnly
// creates nothing, ensureKeep creates it and keeps it whatever the verdict,
// as the data forms do, and ensureRollback removes a leaf it created when the
// verdict refuses it.
type leafCreate int

const (
	checkOnly leafCreate = iota
	ensureKeep
	ensureRollback
)

// judgeRootedDir runs verdict on the directory that rel, validated by
// validateRootDirName, names inside root, which an ensure first creates at
// 0700 when it is absent, then syncs an ensure's parent and confirms the
// name; errors name clean (rootedDir). It is the rooted forms' one path: a
// verdict's failure leaves by verdictErr, and under ensureRollback a leaf
// this call made whose open or verdict then failed is removed (removeCreated).
// owner is the uid a found directory must be owned by. With hold set, which a
// check cannot have, the directory comes back open.
func judgeRootedDir(root *os.Root, rel, clean string, create leafCreate, owner int64, hold bool, verdict func(f *os.File, created bool) error) (*os.Root, error) {
	ensure := create != checkOnly
	d, err := openRootedDir(root, rel, clean, ensure, owner)
	if d != nil {
		defer d.close()
	}
	if err == nil {
		if err = verdict(d.f, d.created); err != nil {
			err = d.verdictErr(err)
		}
	}
	if err != nil {
		if create == ensureRollback && d != nil && d.made != nil && !errors.Is(err, ErrRaced) {
			err = d.pin.removeCreated(filepath.Base(d.rel), d.made, err)
		}
		return nil, err
	}
	if ensure {
		if err := d.sync(); err != nil {
			return nil, err
		}
	}
	if err := d.confirm(); err != nil || !hold {
		return nil, err
	}
	return d.hold()
}

// hold opens the judged directory as a root, which has to be the one the verdict's
// handle is on.
func (d *rootedDir) hold() (*os.Root, error) {
	if holdHook != nil {
		holdHook(d.clean)
	}
	from, name, base := d.root, ".", filepath.Base(d.rel)
	if d.pin != nil {
		from, name = d.pin.root, childDirOpenName(base)
	}
	held, err := from.OpenRoot(name)
	if err != nil {
		err = leafPathErr(err, d.clean)
		if d.pin != nil {
			err = d.racedIf(err, d.leaf, leafLookup(d.pin, base, d.clean))
		}
		return nil, err
	}
	judged, err := d.f.Stat()
	if err == nil {
		var now os.FileInfo
		if now, err = held.Stat("."); err == nil && !os.SameFile(judged, now) {
			err = d.raced(nil)
		}
	}
	if err != nil {
		_ = held.Close()
		return nil, err
	}
	return held, nil
}

// openRootedDir opens rel inside root, creating the leaf at 0700 through the
// pin when ensure is set and it is absent. Any name but "." pins its resolved
// parent once, so the create, the leaf's lstat and open, the sync and a
// rollback address one directory. After a pin it returns d, for the caller to
// close, with its error too, so a leaf it made can be rolled back.
func openRootedDir(root *os.Root, rel, clean string, ensure bool, owner int64) (*rootedDir, error) {
	if rel == "." {
		return openRootDot(root, clean, owner)
	}
	pin, err := pinLeafParent(root, rel, clean, ensure)
	if err != nil {
		return nil, err
	}
	d := &rootedDir{root: root, rel: rel, clean: clean, pin: pin, owner: owner}
	err = d.openLeaf(ensure)
	return d, err
}

// openRootDot opens root's own directory. A refused open is classified by a
// lookup on root's handle, never on root.Name(), which can name another
// directory by then; that lookup fails too once root lost search.
func openRootDot(root *os.Root, clean string, owner int64) (*rootedDir, error) {
	f, err := openDirInRoot(root, ".")
	if err != nil {
		if fi, lerr := root.Lstat("."); lerr == nil {
			return nil, foreignDirErr(err, fi, clean, owner)
		}
		return nil, err
	}
	return &rootedDir{root: root, f: f, rel: ".", clean: clean, owner: owner}, nil
}

// openLeaf opens the leaf through the pin and compares the open with its
// lstat by device and inode, so no verdict and no 0700 set lands on an object
// that compare tells apart from the one the lstat saw. On Linux the lstat's
// handle stays open until the compare, so the number cannot be reused in
// between; elsewhere the compare is of two samples of the number.
func (d *rootedDir) openLeaf(ensure bool) error {
	base := filepath.Base(d.rel)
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
		err = derivedErr(d.clean, "stat the opened directory", err)
	case !os.SameFile(before, fi):
		err = d.raced(nil)
	case d.created:
		err = madeEmpty(f, d.clean)
	}
	if err != nil {
		_ = f.Close()
		return err
	}
	d.f, d.leaf = f, before
	return nil
}

// holdSeenLeaf creates the leaf at 0700 when ensure is set and it is absent,
// reading the identity it made through the pin's root with no new descriptor
// (made), then lstats it through the pin, holding the lstat's handle on
// Linux. A failed lstat of a leaf the mkdir found or made goes to
// changedSince, and a leaf it made that the lstat finds no directory was
// replaced: ErrRaced, holding the type class.
func (d *rootedDir) holdSeenLeaf(base string, ensure bool) (fi os.FileInfo, release func(), err error) {
	if ensure {
		if createErr := d.createLeaf(base); createErr != nil {
			return nil, nil, createErr
		}
	}
	if fi, release, err = d.pin.holdLeaf(base, d.clean); err != nil {
		if ensure {
			err = d.racedIf(err, nil, leafLookup(d.pin, base, d.clean))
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
	if d.made != nil && !os.SameFile(d.made, fi) {
		release()
		return nil, nil, d.raced(nil)
	}
	return fi, release, nil
}

func (d *rootedDir) createLeaf(base string) error {
	created, err := d.pin.mkdir(base, d.clean)
	if err != nil || !created {
		return err
	}
	d.created = true
	if privateDirCreatedHook != nil {
		privateDirCreatedHook(d.clean)
	}
	if d.made, err = d.pin.entry(base, d.clean); err != nil {
		return d.racedIf(err, nil, leafLookup(d.pin, base, d.clean))
	}
	if leafMadeHook != nil {
		leafMadeHook(d.clean)
	}
	return nil
}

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
// directory: a change changedSince finds is ErrRaced, a denied open of that
// same directory is foreignDirErr's answer against the uid it must be owned
// by (racedIfCreated for one this call created), and any other failure is
// the open's own.
func (d *rootedDir) refusedOpen(base string, before os.FileInfo, err error) error {
	now, changed := changedSince(err, before, leafLookup(d.pin, base, d.clean))
	switch {
	case changed:
		return d.raced(err)
	case now != nil:
		want := d.owner
		if d.created {
			want = uidOf(os.Geteuid())
		}
		return racedIfCreated(d.clean, d.created, foreignDirErr(err, now, d.clean, want))
	}
	return err
}

// confirm looks the name up again before a pass is returned, since a pass
// speaks for the name: it pins the parent afresh from root and compares it
// with the pin (so the synced parent holds the leaf), then looks the leaf up
// through the fresh pin and compares it with the opened directory. A change
// a compare or changedSince observes is ErrRaced; one after confirm, or one
// they cannot observe, is not. "." is judged on root's own handle and is not
// looked up again.
func (d *rootedDir) confirm() error {
	if d.pin == nil {
		return nil
	}
	dir, base := filepath.Dir(d.rel), filepath.Base(d.rel)
	fresh, err := pinLeafParent(d.root, d.rel, d.clean, false)
	if err != nil {
		return d.racedIf(err, d.pin.fi, func() (os.FileInfo, error) { return d.root.Stat(dir) })
	}
	defer fresh.close()
	if !os.SameFile(d.pin.fi, fresh.fi) {
		return d.raced(nil)
	}
	if confirmPinHook != nil {
		confirmPinHook(d.clean)
	}
	now, err := fresh.lstat(base, d.clean)
	if err != nil {
		return d.racedIf(err, d.leaf, leafLookup(fresh, base, d.clean))
	}
	if !os.SameFile(d.leaf, now) {
		return d.raced(nil)
	}
	return nil
}

// changedSince is the rooted forms' one reading of err, a failure on a name
// this call had seen, as seen, or only seen present when seen is nil: the
// name changed when err says so (nameMoved), or when lookup, run once more,
// says so or finds another object than seen. now is lookup's object when the
// name did not change, nil when lookup failed too.
func changedSince(err error, seen os.FileInfo, lookup func() (os.FileInfo, error)) (now os.FileInfo, changed bool) {
	if nameMoved(err) {
		return nil, true
	}
	now, lerr := lookup()
	switch {
	case lerr != nil:
		return nil, nameMoved(lerr)
	case seen != nil && !os.SameFile(seen, now):
		return nil, true
	}
	return now, false
}

// nameMoved reads a failure on a name this call had resolved as a change of
// the name: gone or no longer resolving (nameStoppedResolving), changed under
// the open (nameChangedUnderOpen), or refused by os.Root itself
// (rootOwnRefusal), such as a link that now leads out of the root.
func nameMoved(err error) bool {
	return nameStoppedResolving(err) || nameChangedUnderOpen(err) || rootOwnRefusal(err)
}

// racedIf is ErrRaced holding err when changedSince finds the name changed,
// and err otherwise.
func (d *rootedDir) racedIf(err error, seen os.FileInfo, lookup func() (os.FileInfo, error)) error {
	if _, changed := changedSince(err, seen, lookup); changed {
		return d.raced(err)
	}
	return err
}

func leafLookup(p *dirPin, base, clean string) func() (os.FileInfo, error) {
	return func() (os.FileInfo, error) { return p.lstat(base, clean) }
}

// sync names every failure ErrParentNotSynced: the pin was opened readable
// before any create, so no failure here is an unreadable parent. The cause is
// reduced, since the pin's name is this package's spelling.
func (d *rootedDir) sync() error {
	if d.pin == nil {
		return nil
	}
	if err := d.pin.sync(); err != nil {
		return notSyncedErr(filepath.Dir(d.clean), d.created, err)
	}
	return nil
}

// verdictErr names a failure judging the opened leaf by the caller's name.
// The Linux leaf's descriptor carries that name, so its causes stay whole.
// Every other leaf's, and root's own, carries this package's join with
// root.Name(), so its causes are reduced whatever name the error carries,
// and a verdict's own *NameError keeps its class and detail under the
// caller's name.
func (d *rootedDir) verdictErr(err error) error {
	if err == nil || d.f.Name() == d.clean {
		return err
	}
	if ne, ok := err.(*NameError); ok {
		return &NameError{name: new(d.clean), Class: ne.Class, Detail: ne.Detail, cause: holdCause(ReduceOSError(ne.cause.unwrap()))}
	}
	return derivedErr(d.clean, "judge the opened directory", err)
}

func (d *rootedDir) raced(cause error) error {
	return &NameError{name: new(d.clean), Class: ErrRaced, cause: holdCause(cause)}
}

func (d *rootedDir) close() {
	if d.f != nil {
		_ = d.f.Close()
	}
	if d.pin != nil {
		d.pin.close()
	}
}
