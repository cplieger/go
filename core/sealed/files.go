package sealed

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cplieger/go/core/filesafe"
)

// This file is the key file's view of filesafe: the steps the rest of the
// package and its tests are written for, each a few lines on top of it.

// errRaced means that a directory was exchanged between its check and its
// open. A retry finds what is there now.
var errRaced = errors.New("changed between the check and the open")

// reach is there when every user can read a file or list a directory. Whom the
// group lets in is the operator's choice.
type reach struct{}

func (*reach) String() string { return "every user can read it" }

func reachOf(info fs.FileInfo) *reach {
	if filesafe.OpenToAll(info) {
		return &reach{}
	}
	return nil
}

func sameReach(a, b *reach) bool { return (a == nil) == (b == nil) }

// checkDir refuses dir unless it is a directory of the app's user that no
// other user can write to, and returns its reach.
func checkDir(dir string) (*reach, error) {
	info, err := os.Lstat(dir) // #nosec G703 -- the caller's own key path's directory; a look, no open
	if err != nil {
		return nil, err
	}
	return judgeDir(dir, info)
}

// checkDirInRoot is checkDir for name in root, where "." is root itself.
func checkDirInRoot(root *os.Root, name string) (*reach, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	return judgeDir(name, info)
}

func judgeDir(name string, info fs.FileInfo) (*reach, error) {
	err := filesafe.CheckPrivate(info)
	switch {
	case info.Mode().Type() == fs.ModeSymlink:
		err = filesafe.ErrLink
	case !info.IsDir():
		err = filesafe.ErrNotFolder
	case err != nil:
		err = errors.Unwrap(err) // the reason, without the short name beside it
	default:
		return reachOf(info), nil
	}
	return nil, &fs.PathError{Op: "check", Path: name, Err: err}
}

// makeDir makes dir at 0700 where it is missing and checks it.
func makeDir(dir string) error {
	d, err := filesafe.Private(dir)
	if err != nil {
		return err
	}
	return d.Close()
}

// makeDirInRoot is makeDir for name in root, one level.
func makeDirInRoot(root *os.Root, name string) error {
	err := root.Mkdir(name, 0o700)
	switch {
	case err == nil:
		// The umask and a setgid parent change what Mkdir makes.
		err = root.Chmod(name, 0o700)
	case errors.Is(err, fs.ErrExist):
		err = nil
	}
	if err != nil {
		return err
	}
	if _, err := checkDirInRoot(root, name); err != nil {
		return err
	}
	return filesafe.In(root).Sync()
}

// lease is a held lock.
type lease struct{ lock *filesafe.Lock }

// lockFile waits for the lock at path. A lock file of another user is refused:
// its owner could hold it for ever.
func lockFile(ctx context.Context, path string) (*lease, error) {
	dir, err := filesafe.Open(filepath.Dir(path))
	if errors.Is(err, filesafe.ErrNotFolder) {
		// What noDir and with it ErrKeyFileChanged go by.
		err = &fs.PathError{Op: "open", Path: filepath.Dir(path), Err: syscall.ENOTDIR}
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }() // opened read-only: its close loses nothing
	lock, err := dir.Lock(ctx, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	info, err := lock.File().Stat()
	if err == nil && errors.Is(filesafe.CheckPrivate(info), filesafe.ErrNotOurs) {
		err = &fs.PathError{Op: "lock", Path: path, Err: filesafe.ErrNotOurs}
	}
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &lease{lock: lock}, nil
}

// Close releases the lock; the lock file stays.
func (l *lease) Close() error { return l.lock.Close() }

// covers reports whether the locked file is still the one at its path.
func (l *lease) covers() (bool, error) {
	held, err := l.lock.File().Stat()
	if err != nil {
		return false, err
	}
	at, err := os.Lstat(l.lock.File().Name())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(held, at), nil
}

// openFile opens the regular file name in root, never through a link.
func openFile(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	f, err := filesafe.In(root).Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// writeResult is a file that is in place: who can read it, and whether a power
// loss leaves it there.
type writeResult struct {
	Reach   *reach
	Durable bool
}

// writeError is a write that failed after its checks. renamed says that the
// new file may be in place all the same.
type writeError struct {
	err     error
	renamed bool
}

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// writeFile writes data to name in root.
func writeFile(ctx context.Context, root *os.Root, name string, data []byte, mode fs.FileMode) (writeResult, error) {
	if err := ctx.Err(); err != nil {
		return writeResult{}, err
	}
	before, _ := root.Lstat(name) // a failed look leaves nil: unknown
	err := filesafe.In(root).Write(name, data, mode)
	durable := !errors.Is(err, filesafe.ErrNotSynced)
	switch {
	case errors.Is(err, filesafe.ErrLink) || errors.Is(err, filesafe.ErrNotFile):
		return writeResult{}, err
	case err != nil && durable:
		// Over a network a rename can work and still report an error.
		after, _ := root.Lstat(name)
		same := before == nil && after == nil || before != nil && after != nil && os.SameFile(before, after)
		return writeResult{}, &writeError{err: err, renamed: !same}
	}
	res := writeResult{Durable: durable}
	if info, err := root.Lstat(name); err == nil {
		res.Reach = reachOf(info)
	}
	return res, nil
}

// checkPath refuses a path that is empty, relative or holds a NUL byte.
func checkPath(path string) error {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return fs.ErrInvalid
	}
	return nil
}
