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
// absolute forms do, and read-only for an ensure, which fsyncs it, so an
// unreadable parent is refused before any create.
type dirPin struct {
	f  *os.File
	fi os.FileInfo
}

func pinLeafParent(root *os.Root, clean string, readable bool) (*dirPin, error) {
	open := openDirPathInRoot
	if readable {
		open = openDirInRoot
	}
	f, err := open(root, filepath.Dir(clean))
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, descriptorErr(clean, "stat the parent", err)
	}
	return &dirPin{f: f, fi: fi}, nil
}

func (p *dirPin) close() { _ = p.f.Close() }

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

// lookupInRoot looks clean up from root again through a fresh O_PATH parent,
// as the pin was taken (root.Lstat would open that parent read-only), and
// returns that parent's and the leaf's stat.
func lookupInRoot(root *os.Root, clean string) (parent, leaf os.FileInfo, err error) {
	dir, err := openDirPathInRoot(root, filepath.Dir(clean))
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = dir.Close() }()
	if parent, err = dir.Stat(); err != nil {
		return nil, nil, err
	}
	leaf, release, err := lstatLeafAt(dir, filepath.Base(clean), clean)
	if err != nil {
		return nil, nil, err
	}
	release()
	return parent, leaf, nil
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
