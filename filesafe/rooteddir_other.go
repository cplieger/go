//go:build !linux && !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// dirPin is a rooted directory form's handle on its name's resolved parent:
// the caller's root for a direct child, else that parent opened as its own
// root, which os.Root opens read-only. An ensure also holds the parent open
// read-only for its sync, taken before any create.
type dirPin struct {
	root   *os.Root
	fi     os.FileInfo
	parent *os.File
	owned  bool
}

// pinLeafParent pins rel's resolved parent inside root; errors name clean.
func pinLeafParent(root *os.Root, rel, clean string, readable bool) (*dirPin, error) {
	p := &dirPin{root: root}
	if dir := filepath.Dir(rel); dir != "." {
		r, err := root.OpenRoot(childDirOpenName(dir))
		if err != nil {
			return nil, derivedErr(clean, "open the parent", err)
		}
		p.root, p.owned = r, true
	}
	fi, err := p.root.Stat(".")
	if err == nil && readable {
		p.parent, err = openDirInRoot(p.root, ".")
	}
	if err != nil {
		p.close()
		return nil, derivedErr(clean, "open the parent", err)
	}
	p.fi = fi
	return p, nil
}

func (p *dirPin) close() {
	if p.parent != nil {
		_ = p.parent.Close()
	}
	if p.owned {
		_ = p.root.Close()
	}
}

func (p *dirPin) lstat(base, clean string) (os.FileInfo, error) {
	fi, err := p.root.Lstat(base)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return fi, nil
}

// holdLeaf is lstat: with no openat(2) here there is no handle to hold, so the
// identity compare samples the inode number as Lstat reads it.
func (p *dirPin) holdLeaf(base, clean string) (fi os.FileInfo, release func(), err error) {
	fi, err = p.lstat(base, clean)
	return fi, func() {}, err
}

// openDir opens base through os.Root, which follows a link at base, so the
// caller's identity check against the lstat is the refusal here.
func (p *dirPin) openDir(base, clean string) (*os.File, error) {
	f, err := openDirInRoot(p.root, base)
	if err != nil {
		return nil, leafPathErr(err, clean)
	}
	return f, nil
}

func (p *dirPin) mkdir(base, clean string) (bool, error) {
	err := p.root.Mkdir(base, privateDirMode)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, nil
	}
	return false, leafPathErr(err, clean)
}

func (p *dirPin) sync() error { return syncDirFile(p.parent) }

// entry is lstat: os.Root's Lstat of a direct child takes no new descriptor.
func (p *dirPin) entry(base, clean string) (os.FileInfo, error) { return p.lstat(base, clean) }

// removeCreated removes base, the leaf this call created as want saw it,
// through the pin's root (removeCreated); os.Root's Remove there is not
// directory-only (removeHold).
func (p *dirPin) removeCreated(base string, want os.FileInfo, refused error) error {
	return removeCreated(func() (os.FileInfo, error) { return p.root.Lstat(base) },
		func() error { return p.root.Remove(base) }, want, refused)
}
