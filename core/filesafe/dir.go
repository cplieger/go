// Package filesafe saves and reads files so that a crash, a full disk, a
// second process or a link planted by somebody else does no harm. Who can
// change the folder itself can still replace what is in it.
//
// A file is written whole or not at all. What is written is on the disk when
// the call returns nil; on a disk that cannot sync a folder, as some over a
// network, that holds for the content and not for the name. Everything happens in an opened folder, a [Dir]; the
// functions that take a path open the folder for one call. The package is for
// Linux.
package filesafe

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is an opened folder. It stays the same folder when somebody renames it
// or puts another one in its place.
//
// A name may hold folders ("a/b.json"), which must exist. A link among them is
// followed only if it stays inside the Dir; a link as the last part never is.
// A Dir can be used by many goroutines at once.
type Dir struct {
	root *os.Root
	path string
	own  bool // Close closes root
}

// Open opens an existing folder.
func Open(path string) (*Dir, error) {
	if path == "" { // a setting nobody made must not become the working folder
		return nil, pathError("open", path, fs.ErrInvalid)
	}
	path = filepath.Clean(path)
	// The slash lets the kernel open nothing but a folder. Without it a named
	// pipe at path would hold the call until somebody writes to it.
	root, err := os.OpenRoot(path + "/")
	if err != nil {
		return nil, pathError("open", path, err)
	}
	return &Dir{root: root, path: path, own: true}, nil
}

// In is a folder the caller has opened. The caller closes root; Close of the
// Dir does nothing.
func In(root *os.Root) *Dir {
	return &Dir{root: root, path: filepath.Clean(root.Name())}
}

// Private opens a folder for what no other user may change, such as keys. It
// makes the folder and those above it with 0700 when they are missing. It
// refuses a link, a folder of another user and one every user can write to
// (see [CheckPrivate]). The rights of a folder that is there stay as they are.
func Private(path string) (*Dir, error) {
	if path == "" {
		return nil, pathError("open", path, fs.ErrInvalid)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, pathError("open", path, err)
	}
	parent, err := openOrMake(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	name := filepath.Base(path)
	if name == "/" {
		name = "."
	}
	d, err := parent.folder(name)
	if errors.Is(err, fs.ErrPermission) {
		// The usual reason is a folder of another user, and that says more.
		info, look := parent.root.Lstat(name)
		if look == nil && checkPrivate(info) != nil {
			err = pathError("open", path, checkPrivate(info))
		}
	}
	if err != nil {
		return nil, err
	}
	info, err := d.root.Stat(".")
	if err == nil {
		err = checkPrivate(info)
	}
	if err != nil {
		d.Close()
		return nil, pathError("open", path, err)
	}
	return d, nil
}

// openOrMake opens the folder at path after making what is missing of it.
func openOrMake(path string) (*Dir, error) {
	d, err := Open(path)
	if !errors.Is(err, fs.ErrNotExist) || path == "/" {
		return d, err
	}
	parent, err := openOrMake(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return parent.folder(filepath.Base(path))
}

// folder opens the folder name in d and makes it when it is missing. One that
// somebody else makes at the same moment is as good.
func (d *Dir) folder(name string) (*Dir, error) {
	path := filepath.Join(d.path, name)
	made := false
	// Look first: over NFS, making a folder that is there can be answered with
	// "permission denied" or "read-only" instead of "exists".
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		err = d.root.Mkdir(name, 0o700)
		made = err == nil
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, pathError("mkdir", path, err)
		}
		info, err = d.root.Lstat(name)
	}
	switch {
	case err != nil:
		return nil, pathError("open", path, err)
	case info.Mode().Type() == fs.ModeSymlink:
		return nil, pathError("open", path, ErrLink)
	case !info.IsDir():
		return nil, pathError("open", path, ErrNotFolder)
	}
	// "/." for the same reason as the slash in Open.
	root, err := d.root.OpenRoot(name + "/.")
	if err != nil {
		return nil, pathError("open", path, err)
	}
	sub := &Dir{root: root, path: path, own: true}
	err = sub.settle(info, made)
	if err == nil {
		// Also when it was there: whoever made it a moment ago may not have
		// synced it yet, and a power cut would take everything in it along.
		err = d.sync()
	}
	if err != nil {
		sub.Close()
		return nil, pathError("open", path, err)
	}
	return sub, nil
}

// settle proves that d is the folder info was read from, since OpenRoot follows
// a link put there after that, and gives a folder just made its rights.
func (d *Dir) settle(info fs.FileInfo, made bool) error {
	f, err := d.root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	switch {
	case err != nil:
		return err
	case !os.SameFile(info, opened):
		return ErrLink
	case made:
		return setRights(f, 0o700, 0o700)
	}
	return nil
}

// Close closes the folder.
func (d *Dir) Close() error {
	if !d.own {
		return nil
	}
	return d.root.Close()
}

// Path is the path the folder was opened with, for messages.
func (d *Dir) Path() string { return d.path }

// Root is the opened folder itself, for what a Dir does not do, such as giving
// a file to another user. It is closed with the Dir.
func (d *Dir) Root() *os.Root { return d.root }

// parent opens the folder that holds name and returns it with the last part of
// name. All steps of a call go through it, so none can be led elsewhere.
func (d *Dir) parent(name string) (*Dir, string, error) {
	name = filepath.Clean(name)
	switch {
	case !filepath.IsLocal(name):
		return nil, "", ErrOutside
	case name == ".":
		return nil, "", ErrNotFile
	}
	folder := filepath.Dir(name)
	root, err := d.root.OpenRoot(folder + "/.")
	if err != nil {
		return nil, "", err
	}
	return &Dir{root: root, path: filepath.Join(d.path, folder), own: true}, filepath.Base(name), nil
}

// Remove removes a regular file. A file that is gone is no error. Nil means
// that the removal is on the disk.
func (d *Dir) Remove(name string) error {
	return pathError("remove", filepath.Join(d.path, name), d.remove(name))
}

func (d *Dir) remove(name string) error {
	dir, last, err := d.parent(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.root.Lstat(last)
	if err == nil {
		if err = checkRegular(info); err == nil {
			err = dir.root.Remove(last)
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Also when it is gone: the call before this one may have ended with
	// ErrNotSynced.
	return dir.sync()
}

// Sync writes the folder itself to the disk: which names are in it, not what
// is in the files. The other methods do this for what they change.
func (d *Dir) Sync() error { return pathError("sync", d.path, d.sync()) }

func (d *Dir) sync() error {
	f, err := d.root.Open(".")
	if err == nil {
		err = syncFile(f)
		f.Close()
	}
	// Some file systems, mostly over a network, have no sync for a folder.
	// Nothing more can be done there.
	if err == nil || errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrNotSynced, reason(err))
}

// syncFile is a variable so that a test can let the disk fail.
var syncFile = (*os.File).Sync

// CanWrite writes, syncs and removes a small file. The rights of a folder do
// not tell whether that works: a disk can be full or mounted read-only.
func (d *Dir) CanWrite() error {
	f, name, err := d.temp(0o666)
	if err != nil {
		return pathError("write to", d.path, err)
	}
	_, err = f.Write([]byte{0})
	if err == nil {
		err = syncFile(f)
	}
	// Go calls all of them before Or looks for the first error.
	return pathError("write to", d.path, cmp.Or(err, f.Close(), d.root.Remove(name)))
}
