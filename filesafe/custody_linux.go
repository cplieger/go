package filesafe

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// CheckCustody refuses unless dir (a relative one from the working directory)
// and every directory the kernel passes through to reach it, symlink targets
// included and ".." taken from the directory reached, belong to root, the
// effective uid or t.UIDs and no other principal can modify them by mode or
// list. A sticky ancestor is exempt unless its list lets a stranger take it
// or rewrite that list; a symlink in one strangers can write needs a trusted
// owner. leafIsRoot judges dir unexempted, its inheritable write and control
// grants too. Refusals wrap ErrNoCustody: *CustodyError, ErrEmptyPath for "".
func (t Trust) CheckCustody(dir string, leafIsRoot bool) error {
	if dir == "" {
		return errEmptyCustody
	}
	if !filepath.IsAbs(dir) {
		wd, err := os.Getwd()
		if err != nil {
			return &CustodyError{Kind: CustodyExamine, ID: -1, subject: subjectWorkdir, cause: ReduceOSError(err)}
		}
		dir = wd + "/" + dir // not Join: Join cleans ".." lexically
	}
	w := &walk{trust: t, euid: os.Geteuid(), at: "/"}
	pending := components(dir)
	if len(pending) == 0 {
		return checkComponent(w.at, w.euid, leafIsRoot, t)
	}
	if err := checkComponent(w.at, w.euid, false, t); err != nil {
		return err
	}
	w.shared = sharedSticky(w.at, w.euid, t)
	for len(pending) > 0 {
		next, err := w.step(pending[0], leafIsRoot && len(pending) == 1)
		if err != nil {
			return err
		}
		pending = append(next, pending[1:]...)
	}
	if leafIsRoot && !w.rootJudged {
		// The path ended by "..", or by a link to "." or "/", on a directory
		// already judged as an ancestor, whose sticky exemption may have
		// answered first: it is judged as the root now.
		return checkComponent(w.at, w.euid, true, t)
	}
	return nil
}

// CheckCustodyEntry refuses unless the file or directory at path can be
// modified only by root, the effective uid and t.UIDs. Custody of the
// directory holding it does not answer this: directory write permission
// governs adding and renaming entries, not rewriting one that exists. A
// symlink is refused as one, since its own mode grants nothing and chmod
// follows it. The caller checks the entry's type. Refusals are
// CheckCustody's.
func (t Trust) CheckCustodyEntry(path string) error {
	if path == "" {
		return errEmptyCustody
	}
	return t.checkCustodyEntry(path, os.Geteuid())
}

func (t Trust) checkCustodyEntry(path string, euid int) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return &CustodyError{Kind: CustodyExamine, ID: -1, subject: subjectEntry, cause: ReduceOSError(err)}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return &CustodyError{Kind: CustodySymlinkEntry, ID: -1, subject: subjectEntry}
	}
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &CustodyError{Kind: CustodyOwner, ID: -1, subject: subjectEntry}
	}
	if !t.allowsOwner(int(stat.Uid), euid) {
		return t.ownerErr(int(stat.Uid), 0, subjectEntry, CustodyOwner)
	}
	writers, err := writersOf(path, fi, stat)
	if err != nil {
		return &CustodyError{Kind: CustodyUnreadable, ID: -1, subject: subjectEntry, cause: err}
	}
	if p, stranger := t.firstStranger(writers, euid); stranger {
		return t.writerErr(p, 0, 0, subjectEntry, CustodyWriter)
	}
	return nil
}

// errEmptyCustody refuses "", which is not the working directory.
var errEmptyCustody = fmt.Errorf("%w: %w", ErrNoCustody, ErrEmptyPath)

// walk is CheckCustody's position: at is the physical directory reached, every
// directory above it judged on the way down.
type walk struct {
	at         string
	trust      Trust
	euid       int
	hops       int
	shared     bool // at is a sticky directory a stranger can write
	rootJudged bool // at was judged as the root, so it is not judged again
}

// step moves through one component, returning the components a symlink's
// target puts in front of the rest of the path. A directory reached by the
// last component is judged as the root when last is set.
func (w *walk) step(name string, last bool) ([]string, error) {
	w.rootJudged = false
	if name == ".." {
		w.at = filepath.Dir(w.at)
		if !last {
			w.shared = sharedSticky(w.at, w.euid, w.trust)
		}
		return nil, nil
	}
	next := filepath.Join(w.at, name) // one name, no "..": nothing to clean
	fi, err := lstatFn(next)
	if err != nil {
		return nil, &CustodyError{Kind: CustodyExamine, Depth: depthOf(next), ID: -1, subject: subjectComponent, cause: ReduceOSError(err)}
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		if cerr := checkComponent(next, w.euid, last, w.trust); cerr != nil {
			return nil, cerr
		}
		w.at, w.rootJudged = next, last
		if !last {
			w.shared = sharedSticky(w.at, w.euid, w.trust)
		}
		return nil, nil
	}
	if lerr := checkLink(next, fi, w.euid, w.shared, w.trust); lerr != nil {
		return nil, lerr
	}
	w.hops++
	if w.hops > maxSymlinkHops {
		return nil, &CustodyError{Kind: CustodyLoop, Depth: depthOf(next), ID: -1, subject: subjectLink, cause: syscall.ELOOP}
	}
	target, err := os.Readlink(next)
	if err != nil {
		return nil, &CustodyError{Kind: CustodyExamine, Depth: depthOf(next), ID: -1, subject: subjectLink, cause: ReduceOSError(err)}
	}
	if filepath.IsAbs(target) {
		w.at = "/"
		w.shared = sharedSticky(w.at, w.euid, w.trust)
	}
	return components(target), nil
}

// lstatFn is replaced in tests: no unprivileged test can own a symlink as
// another user.
var lstatFn = os.Lstat

// components splits path into its names, dropping empty ones and ".", and
// keeping "..", which only the walk can resolve.
func components(path string) []string {
	var out []string
	for c := range strings.SplitSeq(path, "/") {
		if c != "" && c != "." {
			out = append(out, c)
		}
	}
	return out
}

// depthOf is a physical path's CustodyError.Depth.
func depthOf(path string) int { return len(components(path)) }

// sharedSticky reports whether the directory at path, a physical path, is
// sticky and writable by a stranger by mode or list. An answer it cannot
// obtain counts as shared, which can only add checkSymlink's demand.
func sharedSticky(path string, euid int, trust Trust) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return true
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSticky == 0 {
		return false
	}
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	writers, err := writersOf(path, fi, stat)
	if err != nil {
		return true
	}
	_, shared := trust.firstStranger(writers, euid)
	return shared
}

// checkComponent judges one directory. Its owner must be trusted because the
// owner can widen its mode at any time. A sticky ancestor is exempt from the
// write question, since sticky stops a stranger renaming our entries; the
// protected directory itself is not, since sticky does not stop a stranger
// creating entries in it, and its inheritable entries are judged too, from
// the same read of its lists.
func checkComponent(path string, euid int, leafIsRoot bool, trust Trust) error {
	depth := depthOf(path)
	fi, err := os.Lstat(path)
	if err != nil {
		return &CustodyError{Kind: CustodyExamine, Depth: depth, ID: -1, subject: subjectComponent, cause: ReduceOSError(err)}
	}
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &CustodyError{Kind: CustodyOwner, Depth: depth, ID: -1, subject: subjectComponent}
	}
	mode := fi.Mode()
	if owner := int(stat.Uid); !trust.allowsOwner(owner, euid) {
		return trust.ownerErr(owner, depth, subjectComponent, CustodyOwner)
	}
	if !mode.IsDir() {
		return &CustodyError{Kind: CustodyNotDirectory, Depth: depth, ID: -1, subject: subjectComponent}
	}
	if !leafIsRoot && mode&os.ModeSticky != 0 {
		controllers, ctlErr := controllersOf(path, stat)
		if ctlErr != nil {
			return &CustodyError{Kind: CustodyUnreadable, Depth: depth, ID: -1, cause: ctlErr}
		}
		if stranger, found := trust.firstStranger(controllers, euid); found {
			return trust.writerErr(stranger, depth, mode, subjectDir, CustodyStickyControl)
		}
		return nil
	}
	writers, heirs, err := listWriters(path, fi, stat, leafIsRoot)
	if err != nil {
		return &CustodyError{Kind: CustodyUnreadable, Depth: depth, ID: -1, cause: err}
	}
	if stranger, found := trust.firstStranger(writers, euid); found {
		return trust.writerErr(stranger, depth, mode, subjectDir, CustodyWriter)
	}
	if stranger, found := trust.firstStranger(heirs, euid); found {
		return trust.writerErr(stranger, depth, mode, subjectDir, CustodyInheritedWriter)
	}
	return nil
}

// checkLink judges a symlink on the path by its owner (checkSymlink).
func checkLink(path string, fi os.FileInfo, euid int, parentShared bool, trust Trust) error {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &CustodyError{Kind: CustodyLinkOwner, Depth: depthOf(path), ID: -1, subject: subjectLink}
	}
	return checkSymlink(path, int(stat.Uid), euid, parentShared, trust)
}

// checkSymlink judges a symlink on the path. Replacing a link needs write on
// its directory, which the walk already refuses to strangers, so its owner
// matters only inside a sticky directory strangers can write, where sticky
// lets the link's owner replace it.
func checkSymlink(path string, owner, euid int, parentShared bool, trust Trust) error {
	if !parentShared || trust.allowsOwner(owner, euid) {
		return nil
	}
	return trust.ownerErr(owner, depthOf(path), subjectLink, CustodyLinkOwner)
}

func (t Trust) ownerErr(owner, depth int, subject custodySubject, kind CustodyKind) error {
	return &CustodyError{Kind: kind, Depth: depth, Principal: PrincipalNamedUser, ID: int64(owner), subject: subject, hint: len(t.UIDs) == 0}
}

// writerErr names p; only a user writer gets the Trust.UIDs hint, since no
// declaration covers a group or everyone. An inherited owning group is the
// new entry's, not dir's, so it names no gid.
func (t Trust) writerErr(p principal, depth int, mode os.FileMode, subject custodySubject, kind CustodyKind) error {
	id := int64(p.id)
	if p.kind == principalEveryone || kind == CustodyInheritedWriter && p.kind == principalOwningGroup {
		id = -1
	}
	return &CustodyError{
		Kind: kind, Depth: depth, Principal: p.class(), ID: id, Mode: mode, subject: subject,
		hint: p.kind == principalUser && len(t.UIDs) == 0,
	}
}

func (t Trust) allowsOwner(uid, euid int) bool {
	return uid == euid || uid == 0 || slices.Contains(t.UIDs, uid)
}

// allows reports whether p may write: no group or everyone ever may.
func (t Trust) allows(p principal, euid int) bool {
	return p.kind == principalUser && (p.id == euid || p.id == 0 || slices.Contains(t.UIDs, p.id))
}

func (t Trust) firstStranger(writers []principal, euid int) (principal, bool) {
	for _, p := range writers {
		if !t.allows(p, euid) {
			return p, true
		}
	}
	return principal{}, false
}
