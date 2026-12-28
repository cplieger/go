package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
)

// PrivateDirResult reports the outcome of one EnsurePrivateDir or
// EnsurePrivateDirInRoot call, and only beside a nil error: a non-nil error
// means no verdict, not "nothing happened", since the mkdir may have succeeded
// before a later step failed. Treat a failure as fatal, except
// ErrParentNotSynced: the directory was left in place, and a retry finds it
// and syncs again.
type PrivateDirResult struct {
	// Reach reports who besides the directory's owner can reach it, as
	// CheckDataDir does: nil for the owner alone. The call also logs it as a
	// warning (WithLogger).
	Reach *Reach
	// Mode is the mode read back from the open handle (permission bits plus
	// setuid, setgid and sticky): 0700 for a directory this call created
	// unless the filesystem did not store it, which Reach then reports.
	Mode os.FileMode
	// Created reports whether THIS call created the directory.
	Created bool
	// Repaired reports whether this call changed the directory: the mode of
	// one it created that the filesystem had widened, the access-control
	// entries one it created inherited, or, under WithRepairOwnedDir, the mode
	// of a pre-existing directory that granted group or other access.
	Repaired bool
}

// EnforceMode sets want on the open file or directory f (fchmod), reads the
// mode back from the handle (fstat) and returns what the filesystem stored,
// since the umask narrows a requested mode and an inherited ACL can widen it
// (docs/file-modes.md). A mismatch in the permission, setuid, setgid or sticky
// bits returns ErrModeNotStored with the stored mode. A nil f returns
// ErrUnsafePath; Windows returns ErrModeUnsupported and leaves f unchanged.
func EnforceMode(f *os.File, want os.FileMode) (os.FileMode, error) {
	if f == nil {
		return 0, fmt.Errorf("%w: nil file", ErrUnsafePath)
	}
	if err := modesSupported(); err != nil {
		return 0, fmt.Errorf("%w: EnforceMode", err)
	}
	return setAndReadMode(f, want, filepath.Clean(f.Name()), nameOSErr)
}

// setAndReadMode is EnforceMode's steps on f, whose refusals name name: wrap
// gives an operating-system failure that name, nameOSErr for the caller's own
// file and derivedErr for a descriptor this package opened.
func setAndReadMode(f *os.File, want os.FileMode, name string, wrap func(name, detail string, err error) error) (os.FileMode, error) {
	// (*os.File).Chmod is fchmod(2) on the descriptor, not chmod(2) on the name.
	if err := f.Chmod(want); err != nil {
		return 0, wrap(name, "chmod the open file", err)
	}
	fi, err := f.Stat()
	if err != nil {
		return 0, wrap(name, "stat the open file", err)
	}
	stored, asked := chmodBits(fi.Mode()), chmodBits(want)
	if stored != asked {
		return stored, &ModeNotStoredError{name: new(name), Requested: asked, Stored: stored}
	}
	return stored, nil
}

// enforceMode is EnforceMode for the write path, the probes, the lease and
// the directory forms, on a descriptor this package opened: its refusals name
// name, the destination or name the caller gave, never the descriptor's own
// name, and its causes are reduced (derivedErr). It is a package var so tests
// can stand in for a filesystem that refuses a mode.
var enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
	return setAndReadMode(f, want, name, derivedErr)
}

// chmodBits reduces a mode to the bits chmod(2) can set, dropping the type
// bits so a file and a directory compare.
func chmodBits(m os.FileMode) os.FileMode {
	return m.Perm() | m&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)
}

// octalMode renders chmodBits(m) in chmod(1) octal. os.FileMode keeps setuid,
// setgid and sticky above the low 12 bits, so %o alone would print a sticky
// 0770 as 04000770.
func octalMode(m os.FileMode) string {
	o := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		o |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		o |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		o |= 0o1000
	}
	return fmt.Sprintf("%#o", o)
}

// EnsurePrivateDir creates the one absolute directory level dir if absent,
// owner-only (0700, inherited access-control entries dropped where the
// filesystem allows), through its parent opened once; proves it is a
// directory the effective uid owns, fsyncs the parent and reports its reach
// as CheckDataDir does, logging one path-free warning when it is not nil. A
// found directory is judged, not changed, unless WithRepairOwnedDir narrows
// it. Refusals: CheckDataDir's, ErrInvalidArgument for WithOwner,
// fs.ErrPermission for an unreadable parent, and ErrParentNotSynced (retry).
func EnsurePrivateDir(dir string, opts ...PrivateDirOption) (PrivateDirResult, error) {
	c := buildPrivateDirCfg(opts)
	clean, err := validateAbsClean(dir)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		return PrivateDirResult{}, fmt.Errorf("%w: WithOwner applies to EnsurePrivateDirInRoot only", ErrInvalidArgument)
	}
	res, err := ensurePrivateDir(clean, c)
	return res, nameOSErr(clean, "ensure the private directory", err)
}

// EnsurePrivateDirInRoot is EnsurePrivateDir for name inside root: it creates
// the leaf, opens it and fsyncs the parent, found or created, through one
// handle on name's resolved parent, as EnsureDataDirInRoot does. "." judges
// root's own directory with no create, chmod or sync. Under WithOwner the
// directory it creates is given that owner, and one it finds must already
// have it. Names and arguments are CheckDataDirInRoot's.
func EnsurePrivateDirInRoot(root *os.Root, name string, opts ...PrivateDirOption) (PrivateDirResult, error) {
	if root == nil {
		return PrivateDirResult{}, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	c := buildPrivateDirCfg(opts)
	clean, err := validateRootDirName(name)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if oerr := c.withOwnerErr(clean); oerr != nil {
		return PrivateDirResult{}, oerr
	}
	res, err := ensurePrivateDirInRoot(root, clean, clean, c)
	return res, nameOSErr(clean, "ensure the private directory", err)
}

// CheckPrivateDir judges dir as CheckDataDir does, refusing what it refuses.
// When dir is reachable by others it logs one path-free warning through
// slog.Default() and returns nil.
//
// Deprecated: use CheckDataDir, which returns the reach. CheckPrivateDir no
// longer refuses a directory for its reach and goes at the next major version.
func CheckPrivateDir(dir string) error {
	reach, err := CheckDataDir(dir)
	if err != nil {
		return err
	}
	warnPrivate(slog.Default(), "directory", reach)
	return nil
}

// CheckPrivateDirInRoot is CheckPrivateDir for name inside root, judged as
// CheckDataDirInRoot does.
//
// Deprecated: use CheckDataDirInRoot, which returns the reach.
// CheckPrivateDirInRoot no longer refuses a directory for its reach and goes
// at the next major version.
func CheckPrivateDirInRoot(root *os.Root, name string) error {
	reach, err := CheckDataDirInRoot(root, name)
	if err != nil {
		return err
	}
	warnPrivate(slog.Default(), "directory", reach)
	return nil
}

// warnPrivate's warning names no path: reach, rendered, is its one attribute.
func warnPrivate(l *slog.Logger, what string, reach *Reach) {
	if reach != nil {
		l.Warn("filesafe: private "+what+" is not shown owner-only", "reach", reach.String())
	}
}

// CheckDataDir proves from an open handle that the absolute dir is a
// directory, not a symlink, owned by the effective uid, and reports who else
// can reach it by mode or access-control list: nil for the owner alone, a
// *Reach of Kind ReachDir naming the classes, or Kind ReachUnproven when that
// could not be shown. Reach is the operator's call and never refuses.
// Refusals (errors.Is): ErrEmptyPath, ErrUnsafePath, ErrSymlinkTarget,
// ErrNotDirectory and ErrNotOwned; a missing dir matches fs.ErrNotExist. On
// Windows a valid dir returns ErrModeUnsupported.
func CheckDataDir(dir string) (*Reach, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, err
	}
	reach, err := checkDataDir(clean)
	return reach, nameOSErr(clean, "check the data directory", err)
}

// EnsureDataDir creates the one absolute directory level dir at 0700 if
// absent, through its parent opened once; proves it is a directory the
// effective uid owns, fsyncs the parent and reports its reach as CheckDataDir
// does. It keeps the access-control entries a created directory inherits and
// never changes one it found; a created one whose 0700 was not stored reports
// ReachUnproven. Refusals: CheckDataDir's, fs.ErrPermission for an unreadable
// parent before any create, and ErrParentNotSynced (retry). On Windows a valid
// dir returns ErrModeUnsupported.
func EnsureDataDir(dir string) (*Reach, error) {
	clean, err := validateAbsClean(dir)
	if err != nil {
		return nil, err
	}
	reach, err := ensureDataDir(clean)
	return reach, nameOSErr(clean, "ensure the data directory", err)
}

// CheckDataDirInRoot is CheckDataDir for name inside root, where "." judges
// root's own directory as it is now. A symlink at name is refused, an in-root
// symlinked ancestor resolves, and a name whose identity changes during the
// check is ErrRaced. A relative, NUL-free name that stays inside root is
// required (ErrEmptyPath, ErrUnsafePath), a nil root returns ErrUnsafePath,
// and errors name name, relative to root.
func CheckDataDirInRoot(root *os.Root, name string) (*Reach, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, err
	}
	reach, err := checkDataDirInRoot(root, clean)
	return reach, nameOSErr(clean, "check the data directory", err)
}

// EnsureDataDirInRoot is EnsureDataDir for name inside root: it creates the
// leaf, opens it and fsyncs the parent, found or created, through one handle
// on name's resolved parent, so an unreadable parent is fs.ErrPermission
// before any create, and ErrParentNotSynced names that parent, relative to
// root. "." judges root's own directory with no create, chmod or sync. Names
// and arguments are CheckDataDirInRoot's.
func EnsureDataDirInRoot(root *os.Root, name string) (*Reach, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrUnsafePath)
	}
	clean, err := validateRootDirName(name)
	if err != nil {
		return nil, err
	}
	reach, err := ensureDataDirInRoot(root, clean)
	return reach, nameOSErr(clean, "ensure the data directory", err)
}

// privateDirMode is the mode the private directory forms create with:
// owner-only access.
const privateDirMode os.FileMode = 0o700

// privateDirCreatedHook, when set by a test, runs after a rooted ensure
// created the leaf and before it reads what it made, the point where a
// filesystem that ignores the requested mode has already stored its own.
var privateDirCreatedHook func(dir string)

// ensurePrivateDir is EnsurePrivateDir after path validation: the rooted
// engine (ensurePrivateDirInRoot) on clean's parent, opened once.
func ensurePrivateDir(clean string, c *cfg) (PrivateDirResult, error) {
	root, rel, err := openParentOf(clean)
	if err != nil {
		return PrivateDirResult{}, err
	}
	defer root.Close()
	return ensurePrivateDirInRoot(root, rel, clean, c)
}

// openParentOf opens clean's parent once as a root for an absolute ensure, so
// the create, the verdict, a rollback and the sync go through that one handle
// while errors name clean, and returns the leaf's name inside it: "." for "/",
// which is judged as that root's own directory.
func openParentOf(clean string) (*os.Root, string, error) {
	parent, rel := filepath.Dir(clean), filepath.Base(clean)
	if parent == clean {
		rel = "."
	}
	root, err := os.OpenRoot(dirOpenName(parent))
	if err != nil {
		return nil, "", derivedErr(clean, "open the parent", err)
	}
	return root, rel, nil
}

// ensurePrivateDirInRoot is EnsurePrivateDirInRoot after argument validation,
// for rel inside root with errors naming clean.
func ensurePrivateDirInRoot(root *os.Root, rel, clean string, c *cfg) (PrivateDirResult, error) {
	var (
		res    PrivateDirResult
		judged bool
	)
	_, err := judgeRootedDir(root, rel, clean, ensureRollback, c.foundOwner(), false, func(f *os.File, created bool) (err error) {
		res, err = privateDirVerdict(f, clean, created, c)
		judged = err == nil
		return err
	})
	// The directory stays when its parent sync fails, so its reach is warned
	// on that failing call too.
	if err == nil || judged && errors.Is(err, ErrParentNotSynced) {
		warnPrivate(c.logger, "directory", res.Reach)
	}
	if err != nil {
		return PrivateDirResult{}, err
	}
	return res, nil
}

// foundOwner is the uid a directory the private forms find must be owned by:
// WithOwner's, or else the effective uid.
func (c *cfg) foundOwner() int64 {
	if c.owner != nil {
		return int64(c.owner.UID)
	}
	return uidOf(os.Geteuid())
}

// privateDirVerdict judges the directory f is open on, which this call
// created or found. A created one is owned by the effective uid until
// WithOwner's chown (racedIfCreated). A found one must be owned by
// foundOwner. "." is root's own directory, which WithRepairOwnedDir never
// changes. The caller tries to remove a created directory whose verdict
// failed, but for ErrRaced, so a retry need not find it with lists unseen.
func privateDirVerdict(f *os.File, name string, created bool, c *cfg) (PrivateDirResult, error) {
	want := c.foundOwner()
	if created {
		want = uidOf(os.Geteuid())
	}
	fi, err := statOwnedDir(f, name, want)
	if err != nil {
		return PrivateDirResult{}, racedIfCreated(name, created, err)
	}
	if created {
		return createdPrivateDir(f, fi, name, c)
	}
	return foundPrivateDir(f, fi, name, c.repairOwnedDir && name != ".")
}

func createdPrivateDir(f *os.File, fi os.FileInfo, name string, c *cfg) (PrivateDirResult, error) {
	stored, dropped, err := enforcePrivateCreate(f, name, privateDirMode, true)
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		if cerr := f.Chown(c.owner.UID, c.owner.GID); cerr != nil {
			return PrivateDirResult{}, cerr
		}
	}
	now, err := f.Stat()
	if err != nil {
		return PrivateDirResult{}, err
	}
	if c.owner != nil {
		if oerr := c.owner.readBackErr(now, name); oerr != nil {
			return PrivateDirResult{}, oerr
		}
	}
	mode := chmodBits(now.Mode())
	return PrivateDirResult{
		Reach:    dataReach(f, now, ReachDir, stored),
		Mode:     mode,
		Created:  true,
		Repaired: dropped || mode != chmodBits(fi.Mode()),
	}, nil
}

// readBackErr refuses fi, read back after WithOwner's chown, unless it is
// owned by o's uid and gid.
func (o *DirOwner) readBackErr(fi os.FileInfo, name string) error {
	if err := ownerErr(fi, name, int64(o.UID)); err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int64(st.Gid) != int64(o.GID) {
		return &NameError{name: new(name), Detail: "the group WithOwner set was not stored"}
	}
	return nil
}

// enforcePrivateCreate makes the object f is open on, which this package just
// created as key material, owner-only where the filesystem allows: the
// inherited access-control entries are dropped, then want is set, which
// recomputes an NFSv4 list (the drop comes first: OpenZFS aclmode=restricted
// refuses a chmod over a list, zfsprops(7)). A list or mode the filesystem
// kept is the reach's to report: stored is false for a mode not stored, and
// dropped reports a changed list.
func enforcePrivateCreate(f *os.File, name string, want os.FileMode, dir bool) (stored, dropped bool, err error) {
	if dropped, err = dropInheritedACL(f, dir); err != nil {
		return false, dropped, &NameError{name: new(name), Detail: "drop the inherited access-control entries", cause: holdCause(err)}
	}
	stored, err = setDataMode(f, want, name)
	return stored, dropped, err
}

// enforcePrivateTemp refuses a new WithMode staging temp owned by another
// uid, as a mount that maps its creator to a shared uid leaves it, then makes
// it owner-only where the filesystem allows before any data goes into it, and
// reports its reach then.
func enforcePrivateTemp(f *os.File, dest string) (*Reach, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if oerr := ownerErr(fi, dest, uidOf(os.Geteuid())); oerr != nil {
		return nil, oerr
	}
	stored, _, err := enforcePrivateCreate(f, dest, 0o600, false)
	if err != nil {
		return nil, err
	}
	return stagedReach(f, stored)
}

// foundPrivateDir judges an owned directory this call did not create, as
// found, or, when repair is set and it grants group or other access, after a
// chmod to 0700 (which also recomputes an NFSv4 list's mode entries). No
// other entry is touched by this package; what a chmod does to a list is the
// filesystem's (OpenZFS's aclmode decides).
func foundPrivateDir(f *os.File, fi os.FileInfo, name string, repair bool) (PrivateDirResult, error) {
	found := chmodBits(fi.Mode())
	if !repair || found&0o077 == 0 {
		return PrivateDirResult{Reach: dataReach(f, fi, ReachDir, true), Mode: found}, nil
	}
	// statOwnedDir already proved this directory is ours, which is what makes
	// narrowing it our call rather than an intrusion.
	stored, err := setMode(f, privateDirMode, name)
	if err != nil {
		return PrivateDirResult{}, err
	}
	now, err := f.Stat()
	if err != nil {
		return PrivateDirResult{}, err
	}
	mode := chmodBits(now.Mode())
	return PrivateDirResult{Reach: dataReach(f, now, ReachDir, stored), Mode: mode, Repaired: mode != found}, nil
}

// notSyncedErr is ErrParentNotSynced for parent, a name this package derived,
// so its cause is reduced. The directory stays in place, created or found:
// another caller may already hold a nil verdict on it, and a retry finds it
// and syncs again.
func notSyncedErr(parent string, created bool, err error) error {
	return &NameError{
		name:   new(parent),
		Class:  ErrParentNotSynced,
		Detail: foundOrCreated(created) + "; left in place",
		cause:  holdCause(ReduceOSError(err)),
	}
}

func foundOrCreated(created bool) string {
	if created {
		return "created"
	}
	return "found"
}

// openDirNoFollow opens dir with O_DIRECTORY|O_NOFOLLOW, so the kernel
// refuses a non-directory or a final-component link before this process holds
// a descriptor, and O_NONBLOCK, so a planted FIFO cannot stall the open. Which
// errno names that refusal differs by kernel, hence occupantRefusal.
func openDirNoFollow(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, occupantRefusal(err, dir, func() (os.FileInfo, error) { return os.Lstat(dir) })
	}
	return f, nil
}

// occupantRefusal names a refused open by what lstat finds at dir, since
// each kernel picks its own errno (a link is ENOTDIR on Linux, EMLINK on
// FreeBSD; a socket is EOPNOTSUPP on OpenBSD): ErrSymlinkTarget for a link,
// ErrNotDirectory for another non-directory, foreignDirErr's answer for a
// directory, the open's error for a failed lstat. A name swapped in after
// the failed open can only mislabel the error, never admit a descriptor.
func occupantRefusal(err error, dir string, lstat func() (os.FileInfo, error)) error {
	fi, lerr := lstat()
	switch {
	case lerr != nil:
		return err
	case fi.IsDir():
		return foreignDirErr(err, fi, dir, uidOf(os.Geteuid()))
	case fi.Mode()&os.ModeSymlink != 0:
		return &NameError{name: new(dir), Class: ErrSymlinkTarget, cause: holdCause(err)}
	default:
		return &NameError{name: new(dir), Class: notDirectory(dir, fi.Mode()), cause: holdCause(err)}
	}
}

// racedIfCreated is ErrRaced holding err when err is ErrNotOwned about a
// directory this call created, which mkdir gave the effective uid: another
// owner there means the name, or the object behind it, changed since. Any
// other err comes back as it is.
func racedIfCreated(name string, created bool, err error) error {
	if !created || !errors.Is(err, ErrNotOwned) {
		return err
	}
	return &NameError{name: new(name), Class: ErrRaced, Detail: "the created directory has another owner", cause: holdCause(err)}
}

// foreignDirErr is ErrNotOwned wrapping err when err is a permission error
// and fi, a directory found by a lookup that passed every parent, is not
// owned by want: that directory's own mode is what refused.
func foreignDirErr(err error, fi os.FileInfo, name string, want int64) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if oerr := ownerErr(fi, name, want); oerr != nil {
		return &NameError{name: new(name), Class: oerr, cause: holdCause(err)}
	}
	return err
}

// statOwnedDir stats the OPEN descriptor and refuses anything that is not
// a directory owned by want: the handle, not the path, so no later check
// depends on the name. The type check is not redundant with O_DIRECTORY: it
// stays true even if the open flags ever change.
func statOwnedDir(f *os.File, dir string, want int64) (os.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsDir() {
		return nil, notDirectory(dir, fi.Mode())
	}
	if err := ownerErr(fi, dir, want); err != nil {
		return nil, err
	}
	return fi, nil
}

// ownerErr is the one producer of *NotOwnedError, returned unless fi is
// owned by want, the effective uid or WithOwner's uid.
func ownerErr(fi os.FileInfo, name string, want int64) error {
	euid := uidOf(os.Geteuid())
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &NotOwnedError{name: new(name), Owner: -1, EUID: euid, ExpectedUID: want}
	}
	if int64(st.Uid) != want {
		return &NotOwnedError{name: new(name), Owner: int64(st.Uid), EUID: euid, ExpectedUID: want}
	}
	return nil
}

// uidOf undoes the wrap os.Geteuid applies where int is 32 bits: uid_t is
// an unsigned 32-bit value, so a uid of 2^31 or more arrives negative.
func uidOf(id int) int64 {
	if id < 0 {
		return int64(id) + 1<<32
	}
	return int64(id)
}
