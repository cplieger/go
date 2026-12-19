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
