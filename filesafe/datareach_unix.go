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

// ensureDataDir is EnsureDataDir after path validation: the rooted engine
// on clean's parent, opened once, as ensurePrivateDir runs it.
func ensureDataDir(clean string) (*Reach, error) {
	root, rel, err := openParentOf(clean)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return dataDirInRoot(root, rel, clean, ensureKeep)
}

// checkDataDirInRoot is CheckDataDirInRoot after argument validation.
func checkDataDirInRoot(root *os.Root, clean string) (*Reach, error) {
	return dataDirInRoot(root, clean, clean, checkOnly)
}

// ensureDataDirInRoot is EnsureDataDirInRoot after argument validation.
func ensureDataDirInRoot(root *os.Root, clean string) (*Reach, error) {
	return dataDirInRoot(root, clean, clean, ensureKeep)
}

// dataDirInRoot judges rel inside root as a data directory, errors naming
// clean.
func dataDirInRoot(root *os.Root, rel, clean string, create leafCreate) (*Reach, error) {
	var reach *Reach
	err := judgeRootedDir(root, rel, clean, create, uidOf(os.Geteuid()), func(f *os.File, created bool) (err error) {
		reach, err = dataDirReach(f, clean, created)
		return err
	})
	if err != nil {
		return nil, err
	}
	return reach, nil
}

// dataDirReach is the data-directory verdict on an open directory. One this
// call created gets 0700 set again, since the filesystem may have widened the
// mkdir's mode, but keeps its inherited access-control entries.
func dataDirReach(f *os.File, dir string, created bool) (*Reach, error) {
	fi, err := statOwnedDir(f, dir, uidOf(os.Geteuid()))
	if err != nil {
		return nil, racedIfCreated(dir, created, err)
	}
	shown := true
	if created {
		if shown, err = setDataMode(f, privateDirMode, dir); err != nil {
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
	if err := ownerErr(fi, name, uidOf(os.Geteuid())); err != nil {
		return nil, err
	}
	return dataReach(f, fi, ReachFile, true), nil
}

// stagedReach is a mode option's reach on the staged temp or probe file f;
// stored is false when the filesystem did not store the mode it set.
func stagedReach(f *os.File, stored bool) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return dataReach(f, fi, ReachFile, stored), nil
}

// dataReach reports who besides the object's owner, the uid fi names, can
// reach the object f is open on, as kind, and what a directory's inheritable
// entries hand what is created in it, or ReachUnproven when shown is false,
// the platform reads no list, or a list or the filesystem cannot show it. The
// mode classes stand only where no access list was decoded: under POSIX.1e
// the mode's group field is the list's mask, and OpenZFS's mode is its
// projection of the NFSv4 list; a default list never hides them. It never
// refuses: data reach is the operator's call.
func dataReach(f *os.File, fi os.FileInfo, kind ReachKind, shown bool) *Reach {
	acl, err := fileACLReach(f, fi, ownerUID(fi))
	r := Reach{Kind: kind, Principals: acl.own, FileInheritance: acl.files, DirInheritance: acl.dirs}
	if !acl.decoded {
		r.Principals |= modeClasses(fi.Mode().Perm())
	}
	if err != nil || !shown || !readsLists || !modesEnforced(f) {
		r.Kind = ReachUnproven
		return &r
	}
	if r.Principals|r.FileInheritance|r.DirInheritance == 0 {
		return nil
	}
	return &r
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
