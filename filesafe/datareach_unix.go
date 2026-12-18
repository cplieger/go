//go:build !windows

package filesafe

import (
	"os"
	"syscall"
)

// checkDataDir is CheckDataDir after path validation.
func checkDataDir(clean string) (*Reach, error) {
	f, err := openDirNoFollow(clean)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return dataDirReach(f, clean, false)
}

// ensureDataDir is EnsureDataDir after path validation.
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
	reach, err := dataDirReach(f, clean, created)
	if err != nil {
		return nil, err
	}
	if err := syncParent(clean, created); err != nil {
		return nil, err
	}
	return reach, nil
}

// checkDataDirInRoot is CheckDataDirInRoot after argument validation.
func checkDataDirInRoot(root *os.Root, clean string) (*Reach, error) {
	d, err := openRootedDir(root, clean, false)
	if err != nil {
		return nil, err
	}
	defer d.close()
	reach, err := dataDirReach(d.f, clean, false)
	if err != nil {
		return nil, d.verdictErr(err)
	}
	if err := d.confirm(); err != nil {
		return nil, err
	}
	return reach, nil
}

// ensureDataDirInRoot is EnsureDataDirInRoot after argument validation.
func ensureDataDirInRoot(root *os.Root, clean string) (*Reach, error) {
	d, err := openRootedDir(root, clean, true)
	if err != nil {
		return nil, err
	}
	defer d.close()
	reach, err := dataDirReach(d.f, clean, d.created)
	if err != nil {
		return nil, d.verdictErr(err)
	}
	if err := d.sync(); err != nil {
		return nil, err
	}
	if err := d.confirm(); err != nil {
		return nil, err
	}
	return reach, nil
}

// dataDirReach is the data-directory verdict on an open directory. One this
// call created gets 0700 set again, since the filesystem may have widened the
// mkdir's mode, but keeps its inherited access-control entries.
func dataDirReach(f *os.File, dir string, created bool) (*Reach, error) {
	fi, err := statOwnedDir(f, dir)
	if err != nil {
		return nil, err
	}
	shown := true
	if created {
		if shown, err = setDataMode(f, privateDirMode); err != nil {
			return nil, err
		}
		if fi, err = f.Stat(); err != nil {
			return nil, err
		}
	}
	return dataReach(f, fi, ReachDir, shown), nil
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

// dataReach reports who besides the object's owner, the uid fi names, can
// reach the object f is open on, as kind, or as ReachUnproven when shown is
// false, the platform reads no list, or the list or filesystem cannot show it.
// The mode classes stand only where no list was decoded: under POSIX.1e the
// mode's group field is the list's mask, and OpenZFS's mode is its projection
// of the NFSv4 list. It never refuses: data reach is the operator's call.
func dataReach(f *os.File, fi os.FileInfo, kind ReachKind, shown bool) *Reach {
	classes, decoded, err := fileACLReach(f, fi, ownerUID(fi))
	if !decoded {
		classes |= modeClasses(fi.Mode().Perm())
	}
	if err != nil || !shown || !readsLists || !modesEnforced(f) {
		return &Reach{Kind: ReachUnproven, Principals: classes}
	}
	if classes == 0 {
		return nil
	}
	return &Reach{Kind: kind, Principals: classes}
}

// ownerUID is the uid fi names, or -1 when the filesystem reports none, which
// fileACLReach refuses before comparing it.
func ownerUID(fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

func modeClasses(perm os.FileMode) PrincipalClass {
	var c PrincipalClass
	if perm&0o070 != 0 {
		c |= PrincipalGroupBits
	}
	if perm&0o007 != 0 {
		c |= PrincipalOtherBits
	}
	return c
}

func probeReach(f *os.File, name string) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	switch {
	case fi.Mode().IsRegular():
		return dataReach(f, fi, ReachFile, true), nil
	case fi.IsDir():
		return dataReach(f, fi, ReachDir, true), nil
	}
	return nil, notRegular(name, fi.Mode())
}
