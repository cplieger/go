package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// OpenRegularInRoot opens name inside root read-only and returns the open
// descriptor with that descriptor's FileInfo, refusing anything not a regular
// file with ErrNotRegular naming the mode. An in-root symlink resolves;
// OpenRegularInRootNoFollow refuses one. The caller owns the file and root. A
// relative, NUL-free name is required (ErrEmptyPath, ErrUnsafePath) and a nil
// root returns ErrUnsafePath. An operating-system failure arrives as a
// *NameError over the root's own error, which errors.Is and errors.As still
// reach.
func OpenRegularInRoot(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootName(name)
	if err != nil {
		return nil, nil, err
	}

	f, err := root.OpenFile(clean, readFlags, 0)
	if err != nil {
		refusal := socketRefusal(err, clean, func() (os.FileInfo, error) { return root.Stat(clean) })
		return nil, nil, nameOSErr(clean, "open the file", refusal)
	}
	fi, err := statRegular(f, clean)
	if err != nil {
		_ = f.Close()
		// The descriptor's name joins root.Name() and clean.
		return nil, nil, derivedErr(clean, "stat the open file", err)
	}
	return f, fi, nil
}

// OpenRegular opens the absolute path read-only and returns the open descriptor with that
// descriptor's FileInfo. It follows links, since a certificate that certbot renews and a
// secret that Kubernetes mounts are links, and judges what it opened: anything but a
// regular file is refused with ErrNotRegular. A link that leads nowhere is a
// [*BrokenLinkError]. Who owns the file is not judged. The open does not block, so a FIFO
// cannot stall the caller.
func OpenRegular(path string) (*os.File, os.FileInfo, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := openRead(clean)
	if err != nil {
		return nil, nil, nameOSErr(clean, "open the file", brokenLink(clean, err))
	}
	fi, err := statRegular(f, clean)
	if err != nil {
		_ = f.Close()
		return nil, nil, nameOSErr(clean, "stat the open file", err)
	}
	return f, fi, nil
}

// brokenLink is err, or a *BrokenLinkError when err says that nothing is there and a link
// leads to what is missing. It looks after the open, so a file that has come meanwhile
// leaves err as it is.
func brokenLink(path string, err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, walk := filepath.EvalSymlinks(path)
	missing, ok := errors.AsType[*fs.PathError](walk)
	if !ok || !errors.Is(walk, fs.ErrNotExist) {
		return err
	}
	gone := filepath.Clean(missing.Path)
	// The first name of path whose folder is there: when that name itself is what is
	// missing, no link is broken, whatever links lead to its folder.
	name := path
	dir, dirErr := filepath.EvalSymlinks(filepath.Dir(name))
	for dirErr != nil && name != filepath.Dir(name) {
		name = filepath.Dir(name)
		dir, dirErr = filepath.EvalSymlinks(filepath.Dir(name))
	}
	if filepath.Join(dir, filepath.Base(name)) == gone {
		return err
	}
	return &BrokenLinkError{name: new(path), target: new(gone), cause: holdCause(ReduceOSError(err))}
}

// OpenRegularNoFollow opens the absolute path read-only and returns the open
// descriptor with that descriptor's FileInfo, refusing anything not a regular
// file with ErrNotRegular naming the mode, and a symlink at the final
// component with ErrSymlinkTarget, as OpenRegularInRootNoFollow does.
// Ancestor components are not pinned, and the open is non-blocking so a FIFO
// cannot stall the caller. An operating-system failure arrives as a
// *NameError over the filesystem's own error, which errors.Is still matches.
// On Windows the handle does not block a filesafe write of the file.
func OpenRegularNoFollow(path string) (*os.File, os.FileInfo, error) {
	clean, err := validateAbsClean(path)
	if err != nil {
		return nil, nil, err
	}

	f, err := openNoFollow(clean)
	if err != nil {
		return nil, nil, nameOSErr(clean, "open the file", err)
	}
	fi, err := statRegular(f, clean)
	if err != nil {
		_ = f.Close()
		return nil, nil, nameOSErr(clean, "stat the open file", err)
	}
	return f, fi, nil
}

// socketRefusal turns the errno a Unix socket's open(2) answers, ENXIO on
// Linux (also a device with no driver) and EOPNOTSUPP on macOS, the BSDs and
// illumos (xnu vn_authorize_open_existing, vn_open, vn_openat), into the
// *NotRegularError the descriptor check would have given, reading what is at
// name with stat. Other errors, or a name stat finds regular or cannot read,
// come back as they are.
func socketRefusal(err error, name string, stat func() (os.FileInfo, error)) error {
	if !errors.Is(err, syscall.ENXIO) && !errors.Is(err, syscall.EOPNOTSUPP) {
		return err
	}
	fi, statErr := stat()
	if statErr != nil || fi.Mode().IsRegular() {
		return err
	}
	return notRegular(name, fi.Mode())
}

// statRegular stats the open descriptor, never the path, so the verdict is
// about the file actually opened.
func statRegular(f *os.File, name string) (os.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, notRegular(name, fi.Mode())
	}
	return fi, nil
}

// OpenRegularInRootNoFollow is OpenRegularInRoot that refuses a symlink at the
// final component with ErrSymlinkTarget instead of resolving it. A name whose
// identity changes between the check and the open is ErrRaced. It is a
// separate function so that no zero-value option selects the permissive
// policy. The ancestors resolve once, through root, in-root links included,
// and the check, the open and a refusal's second look all run in the
// directory that reached (docs/confinement.md has each platform's leaf open).
func OpenRegularInRootNoFollow(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	if root == nil {
		return nil, nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, nil, err
	}

	parent, base, err := openLeafParentInRoot(root, clean)
	if err != nil {
		return nil, nil, derivedErr(clean, "stat the name", err)
	}
	defer parent.close()
	lstat := func() (os.FileInfo, error) {
		fi, lerr := parent.lstat(base)
		return fi, leafPathErr(lerr, clean)
	}
	before, err := lstat()
	if err != nil {
		return nil, nil, nameOSErr(clean, "stat the name", err)
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, nil, &NameError{name: new(clean), Class: ErrSymlinkTarget}
	}
	if !before.Mode().IsRegular() {
		return nil, nil, notRegular(clean, before.Mode())
	}

	if pinOpenHook != nil {
		pinOpenHook(clean)
	}
	f, err := parent.open(base, filepath.Join(root.Name(), clean), os.O_RDONLY)
	if err != nil {
		return nil, nil, nameOSErr(clean, "open the file", racedLookup(lstat, clean, before, leafPathErr(err, clean)))
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		// The descriptor's name joins root.Name() and clean.
		return nil, nil, derivedErr(clean, "stat the open file", err)
	}
	if err := confirmRegularOpen(before, fi, clean); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// confirmRegularOpen is the verdict on the descriptor opened at clean, after
// an Lstat there proved a regular file. The type check comes first, because
// os.SameFile compares device and inode alone (os/types_unix.go): a FIFO or
// device node holding an inode number the original released would otherwise
// pass as the same file and be returned as a regular one. Either
// contradiction is ErrRaced, since the name no longer holds what was
// inspected, and a retry can cure it.
func confirmRegularOpen(before, fi os.FileInfo, clean string) error {
	if !fi.Mode().IsRegular() {
		return &NameError{name: new(clean), Class: ErrRaced, Detail: "the opened file is not a regular file"}
	}
	if !os.SameFile(before, fi) {
		return &NameError{name: new(clean), Class: ErrRaced, Detail: "the file at the name was replaced"}
	}
	return nil
}

// openNoFollow opens clean read-only, refusing a final-component symlink with
// ErrSymlinkTarget.
func openNoFollow(clean string) (*os.File, error) {
	f, err := os.OpenFile(clean, readFlags|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, noFollowRefusal(err, clean, func() (os.FileInfo, error) { return os.Lstat(clean) })
	}
	return f, nil
}

// noFollowRefusal names what an O_NOFOLLOW open of name refused, reading
// what is at name with lstat: ErrSymlinkTarget for ELOOP (an ancestor loop
// too) or a link, since FreeBSD and DragonFly refuse a final link with
// EMLINK, NetBSD with EFTYPE and DragonFly also with EINVAL (Go's
// os.isNoFollowErr), and socketRefusal's verdict otherwise.
func noFollowRefusal(err error, name string, lstat func() (os.FileInfo, error)) error {
	if errors.Is(err, syscall.ELOOP) {
		return &NameError{name: new(name), Class: ErrSymlinkTarget, cause: holdCause(err)}
	}
	fi, lerr := lstat()
	if lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return &NameError{name: new(name), Class: ErrSymlinkTarget, cause: holdCause(err)}
	}
	return socketRefusal(err, name, func() (os.FileInfo, error) { return fi, lerr })
}
