//go:build !windows

package filesafe

import (
	"errors"
	"os"
)

// checkDataDir is CheckDataDir after path validation.
func checkDataDir(clean string) (*Reach, error) {
	f, err := openDirNoFollow(clean)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := statOwnedDir(f, clean)
	if err != nil {
		return nil, err
	}
	return dataReach(f, fi, ReachDir, true), nil
}

// ensureDataDir is EnsureDataDir after path validation. A created directory
// gets 0700 set again, since the filesystem may have widened the mkdir's
// mode, but keeps its inherited access-control entries.
func ensureDataDir(clean string) (*Reach, error) {
	created, err := mkdirPrivate(clean)
	if err != nil {
		return nil, err
	}
	if created && privateDirCreatedHook != nil {
		privateDirCreatedHook(clean)
	}
	f, err := openDirNoFollow(clean)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := statOwnedDir(f, clean)
	if err != nil {
		return nil, err
	}
	shown := true
	if created {
		if _, merr := enforceMode(f, privateDirMode); merr != nil {
			if _, notStored := errors.AsType[*ModeNotStoredError](merr); !notStored {
				return nil, merr
			}
			shown = false
		}
		if fi, err = f.Stat(); err != nil {
			return nil, err
		}
	}
	reach := dataReach(f, fi, ReachDir, shown)
	if err := syncParent(clean, created); err != nil {
		return nil, err
	}
	return reach, nil
}

// checkDataFile is CheckDataFile after the nil check.
func checkDataFile(f *os.File, name string) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return checkDataFileHandle(f, fi, name)
}

// checkDataFileHandle judges the file f is open on and fi describes as a data
// file, naming a refusal name. The lease runs its lock file through it.
func checkDataFileHandle(f *os.File, fi os.FileInfo, name string) (*Reach, error) {
	if !fi.Mode().IsRegular() {
		return nil, notRegular(name, fi.Mode())
	}
	if err := ownerErr(fi, name); err != nil {
		return nil, err
	}
	return dataReach(f, fi, ReachFile, true), nil
}

// stagedReach is a WithDataMode write's reach on its staged temp; stored is
// false when the filesystem did not store the mode the write set.
func stagedReach(f *os.File, stored bool) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return dataReach(f, fi, ReachFile, stored), nil
}

// dataReach reports who besides the owner can reach the object f is open on
// and fi describes, as kind, or as ReachUnproven when shown is false or the
// list or filesystem cannot show it. It never refuses: data reach is the
// operator's call.
func dataReach(f *os.File, fi os.FileInfo, kind ReachKind, shown bool) *Reach {
	var classes PrincipalClass
	if fi.Mode().Perm()&0o077 != 0 {
		classes = PrincipalModeBits
	}
	acl, err := fileACLReach(f, fi, os.Geteuid())
	classes |= acl
	if err != nil || !shown || !modesEnforced(f) {
		return &Reach{Kind: ReachUnproven, Principals: classes}
	}
	if classes == 0 {
		return nil
	}
	return &Reach{Kind: kind, Principals: classes}
}
