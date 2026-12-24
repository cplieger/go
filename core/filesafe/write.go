package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteFile is [Dir.Write] in the folder of path.
func WriteFile(path string, data []byte, mode fs.FileMode) error {
	d, err := Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Write(filepath.Base(path), data, mode)
}

// Write puts data into the file name, which it makes or replaces. Whatever
// happens, the file holds the whole old or the whole new content. Nil means
// that the new content is on the disk. The file gets the rights of mode,
// whatever the umask is and whatever the old file had.
//
// Of two writers at the same time the last one wins; use [Dir.Lock] around
// reading and writing when no change may be lost.
func (d *Dir) Write(name string, data []byte, mode fs.FileMode) error {
	p, err := d.Create(name, mode)
	if err != nil {
		return err
	}
	defer p.Abort()
	if _, err := p.Write(data); err != nil {
		return err
	}
	return p.Commit()
}

// Pending is a file that is being written. Nobody sees it before Commit.
type Pending struct {
	dir  *Dir // the folder of the file
	f    *os.File
	err  error // of the first write that failed
	path string
	name string
	temp string
	mode fs.FileMode
	done bool
}

// Create is Write for content that comes piece by piece. End it with Commit or
// Abort; a deferred Abort is right in both cases.
func (d *Dir) Create(name string, mode fs.FileMode) (*Pending, error) {
	p := &Pending{path: filepath.Join(d.path, name), mode: mode.Perm()}
	if err := p.open(d, name); err != nil {
		return nil, pathError("write", p.path, err)
	}
	return p, nil
}

func (p *Pending) open(d *Dir, name string) (err error) {
	if p.dir, p.name, err = d.parent(name); err != nil {
		return err
	}
	// A rename replaces links, pipes and sockets as well. Whoever put one
	// there did not mean this file.
	info, err := p.dir.root.Lstat(p.name)
	switch {
	case err == nil:
		err = checkRegular(info)
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	}
	if err == nil {
		p.f, p.temp, err = p.dir.temp(p.mode)
	}
	if err != nil {
		p.dir.Close()
	}
	return err
}

// Write adds b to the new content.
func (p *Pending) Write(b []byte) (int, error) {
	n, err := p.f.Write(b)
	if p.err == nil {
		p.err = err
	}
	return n, pathError("write", p.path, err)
}

// Commit puts the new content in place. It fails when a Write before it has
// failed, so a caller that missed that error does not save half a file.
func (p *Pending) Commit() error { return pathError("write", p.path, p.commit()) }

func (p *Pending) commit() error {
	if p.done {
		return fs.ErrClosed
	}
	// This also removes the temporary file after a rename that reports an
	// error; on a network disk it may have worked all the same.
	defer p.Abort()
	if p.err != nil {
		return p.err
	}
	if err := setRights(p.f, p.mode, p.mode); err != nil {
		return err
	}
	// Content first, name second: the other way round a power cut could leave
	// the name with an empty file.
	if err := syncFile(p.f); err != nil {
		return err
	}
	// A network disk may report only here that it could not store the content.
	if err := p.f.Close(); err != nil {
		return err
	}
	if err := p.dir.root.Rename(p.temp, p.name); err != nil {
		return err
	}
	return p.dir.sync()
}

// Abort drops the new content. After Commit it does nothing.
func (p *Pending) Abort() {
	if p.done {
		return
	}
	p.done = true
	p.f.Close()
	// What cannot be removed is left to Sweep.
	_ = p.dir.root.Remove(p.temp)
	p.dir.Close()
}
