package filesafe

import (
	"errors"
	"fmt"
	"os"
)

// OpenPrivateDir makes or finds the folder dir for keys, judges it and hands it back
// open: what is done through the root happens in the folder that was judged, whatever
// has its name by then. A folder it makes is owner-only (0700, inherited access-control
// entries dropped where the filesystem allows), and one it finds stays as it is. The
// parent must exist, and is synced. The [*Reach] says who besides the owner can reach
// the folder, nil for nobody, and refuses nothing. Refusals are [CheckDataDir]'s, and
// fs.ErrPermission for a parent that cannot be read or a folder that cannot be entered.
// After [ErrRaced] and [ErrParentNotSynced] a retry can succeed. The caller closes the
// root, whose Name is not dir: use dir in a message.
func OpenPrivateDir(dir string) (*os.Root, *Reach, error) {
	return heldAbs(dir, "open the private directory", holdPrivateDir)
}

// OpenPrivateDirInRoot is [OpenPrivateDir] for name inside root, resolved as
// [CheckDataDirInRoot] does. "." judges root's own folder and makes, changes and syncs
// nothing.
func OpenPrivateDirInRoot(root *os.Root, name string) (*os.Root, *Reach, error) {
	return heldInRoot(root, name, "open the private directory", holdPrivateDir)
}

// OpenDataDir is [OpenPrivateDir] for data: a folder it makes keeps the access-control
// entries it inherits, which the Reach then names.
func OpenDataDir(dir string) (*os.Root, *Reach, error) {
	return heldAbs(dir, "open the data directory", holdDataDir)
}

// OpenDataDirInRoot is [OpenDataDir] for name inside root, as [OpenPrivateDirInRoot] is
// for keys.
func OpenDataDirInRoot(root *os.Root, name string) (*os.Root, *Reach, error) {
	return heldInRoot(root, name, "open the data directory", holdDataDir)
}

// OpenRootNoFollow opens the folder at the absolute dir as a root. A link there is
// [ErrSymlinkTarget] and anything else that is no folder [ErrNotDirectory]; links above
// dir are followed. It makes nothing and judges neither owner nor reach, so it is for a
// folder that somebody else provides: one of your own is [OpenDataDir]'s. The folder
// above dir has to be readable. When dir changes during the call it looks once
// more, and after [ErrRaced] a retry can succeed. The caller closes the root, whose Name is not dir: use dir in a
// message.
func OpenRootNoFollow(dir string) (*os.Root, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, err
	}
	parent, rel, err := openParentOf(clean)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	held, err := pinDirInRoot(parent, rel)
	if errors.Is(err, ErrRaced) {
		// The first look at an automount point sees the point, and the open the folder it mounts.
		held, err = pinDirInRoot(parent, rel)
	}
	return held, pinnedAs(clean, err)
}

// pinnedAs gives a pin's refusal, which names the last component of clean, the whole
// name the caller knows.
func pinnedAs(clean string, err error) error {
	ne, ok := err.(*NameError) //nolint:errorlint // the pin's own refusal, never one it wraps
	if !ok {
		return err
	}
	class := ne.Class
	if nd, other := class.(*NotDirectoryError); other { //nolint:errorlint // the refusal's own class
		class = notDirectory(clean, nd.Mode)
	}
	return &NameError{name: new(clean), Class: class, Detail: ne.Detail, cause: ne.cause}
}

// holdDir makes or finds rel inside root, judges it and opens it, errors naming clean.
type holdDir func(root *os.Root, rel, clean string) (*os.Root, *Reach, error)

func heldAbs(dir, what string, hold holdDir) (*os.Root, *Reach, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, nil, err
	}
	parent, rel, err := openParentOf(clean)
	if err != nil {
		return nil, nil, nameOSErr(clean, what, err)
	}
	defer parent.Close()
	held, reach, err := hold(parent, rel, clean)
	return held, reach, nameOSErr(clean, what, err)
}

func heldInRoot(root *os.Root, name, what string, hold holdDir) (*os.Root, *Reach, error) {
	if root == nil {
		return nil, nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, nil, err
	}
	held, reach, err := hold(root, clean, clean)
	return held, reach, nameOSErr(clean, what, err)
}

func holdDataDir(root *os.Root, rel, clean string) (*os.Root, *Reach, error) {
	return judgeRootedDir(root, rel, clean, ensureKeep, dataDirReach)
}

func holdPrivateDir(root *os.Root, rel, clean string) (*os.Root, *Reach, error) {
	return judgeRootedDir(root, rel, clean, ensureRollback, privateDirVerdict)
}
