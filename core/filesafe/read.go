package filesafe

import (
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

// noWait keeps an open from following a link at the last part of the name and
// from waiting at a named pipe. It changes nothing for a regular file.
const noWait = syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC

// Inside reports whether path is root or lies below it, going by the two names
// alone. For a file somebody else may name or move, open root as a [Dir]
// instead: a link or a rename changes where a name leads. Nothing is inside of
// "", which is a root nobody set.
func Inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return root != "" && err == nil && filepath.IsLocal(rel)
}

// ReadFile is [Dir.Read] for a path.
func ReadFile(path string, limit int64) ([]byte, error) {
	f, err := OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadFrom(f, limit)
}

// OpenFile is [Dir.Open] for a path. It needs no right to list the folder.
func OpenFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|noWait, 0)
	if err == nil {
		f, err = onlyRegular(f)
	}
	return f, pathError("open", path, err)
}

// Read reads a regular file of at most limit bytes.
func (d *Dir) Read(name string, limit int64) ([]byte, error) {
	f, err := d.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadFrom(f, limit)
}

// Open opens a regular file for reading. The caller closes it.
func (d *Dir) Open(name string) (*os.File, error) {
	f, err := d.open(name, os.O_RDONLY)
	return f, pathError("open", filepath.Join(d.path, name), err)
}

// open opens a regular file. os.Root cannot do this: it follows a link at the
// last part of the name as long as that stays inside.
func (d *Dir) open(name string, flags int) (*os.File, error) {
	dir, last, err := d.parent(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	folder, err := dir.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	fd, err := -1, error(syscall.EINTR)
	for err == syscall.EINTR {
		fd, err = syscall.Openat(int(folder.Fd()), last, flags|noWait, 0o600)
	}
	if err != nil {
		return nil, err
	}
	return onlyRegular(os.NewFile(uintptr(fd), filepath.Join(dir.path, last)))
}

func onlyRegular(f *os.File) (*os.File, error) {
	info, err := f.Stat()
	if err == nil {
		err = checkRegular(info)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func checkRegular(info fs.FileInfo) error {
	switch {
	case info.Mode().Type() == fs.ModeSymlink:
		return ErrLink
	case !info.Mode().IsRegular():
		return ErrNotFile
	}
	return nil
}

// ReadFrom reads what is left of an opened file. It refuses a file of more than
// limit bytes, also one that grows past limit while it is read.
func ReadFrom(f *os.File, limit int64) ([]byte, error) {
	data, err := readFrom(f, limit)
	return data, pathError("read", filepath.Clean(f.Name()), err)
}

func readFrom(f *os.File, limit int64) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, ErrTooLarge
	}
	stop := limit
	if stop < math.MaxInt64 {
		stop++ // one more byte shows that the file has grown
	}
	data, err := io.ReadAll(io.LimitReader(f, stop))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}
