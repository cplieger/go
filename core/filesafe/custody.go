package filesafe

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var (
	// ErrNoCustody is what every refusal from Trust.CheckCustody and
	// Trust.CheckCustodyEntry wraps: inside a *CustodyError, or beside
	// ErrEmptyPath for an empty path. Match with errors.Is; for the depth and
	// the principal, errors.As a *CustodyError.
	ErrNoCustody = errors.New("filesafe: not under this process's exclusive control")
	// ErrCustodyUnsupported is returned by Trust.CheckCustody and
	// Trust.CheckCustodyEntry off Linux, where package syscall reads no
	// access-control list. It wraps errors.ErrUnsupported.
	ErrCustodyUnsupported = fmt.Errorf("filesafe: custody is judged only on Linux: %w", errors.ErrUnsupported)
)

// Trust is the users, beside root and the effective uid, whose write access
// the caller declares acceptable to the custody judge: filesafe can see that
// a uid may write, never that it is already privileged on the host. No group
// and never everyone can be declared, since a group grant reaches every
// current and future member, and membership of group 0 is not root's
// privilege.
type Trust struct {
	UIDs []int
}

// CustodyKind is what a [CustodyError] refused.
type CustodyKind uint8

const (
	// CustodyOwner is a directory or entry owned by a uid other than root,
	// the effective uid and Trust.UIDs, who can widen its mode at any time.
	// ID is -1 when the filesystem reported no owner.
	CustodyOwner CustodyKind = iota + 1
	// CustodyWriter is a directory or entry another principal can modify,
	// by mode or access-control list.
	CustodyWriter
	// CustodyStickyControl is a sticky ancestor whose access-control list
	// lets another principal take its ownership or rewrite that list, either
	// of which removes the protection the sticky bit gives.
	CustodyStickyControl
	// CustodyLinkOwner is a symlink on the path owned by an untrusted uid
	// inside a sticky directory others can write, so its owner can repoint it.
	CustodyLinkOwner
	// CustodyNotDirectory is a component of the path that is not a directory.
	CustodyNotDirectory
	// CustodySymlinkEntry is an entry given to CheckCustodyEntry that is a
	// symlink.
	CustodySymlinkEntry
	// CustodyLoop is a chain that has not resolved after 40 symbolic links,
	// Linux's own limit. It wraps syscall.ELOOP.
	CustodyLoop
	// CustodyUnreadable is an access-control list that could not be read or
	// decoded: one this package cannot evaluate is not proof there is nothing
	// to find.
	CustodyUnreadable
	// CustodyExamine is a component, link or the working directory that could
	// not be examined. It wraps the operating system's errno.
	CustodyExamine
)

// String names the kind in words.
func (k CustodyKind) String() string {
	switch k {
	case CustodyOwner:
		return "owner"
	case CustodyWriter:
		return "writer"
	case CustodyStickyControl:
		return "sticky control"
	case CustodyLinkOwner:
		return "link owner"
	case CustodyNotDirectory:
		return "not a directory"
	case CustodySymlinkEntry:
		return "symlink entry"
	case CustodyLoop:
		return "symlink loop"
	case CustodyUnreadable:
		return "unreadable access-control list"
	case CustodyExamine:
		return "examine"
	default:
		return fmt.Sprintf("CustodyKind(%d)", uint8(k))
	}
}

// custodySubject is what a CustodyError's message is about.
type custodySubject uint8

const (
	subjectDir custodySubject = iota
	subjectComponent
	subjectLink
	subjectEntry
	subjectWorkdir
)

// CustodyError reports a custody refusal. It holds no path: Depth locates the
// refused directory or link on the physical path the walk reached. It
// unwraps to ErrNoCustody and, when it has one, to its cause: an
// operating-system error with its path taken out (ReduceOSError), or the
// reason an access-control list could not be evaluated.
type CustodyError struct {
	cause error
	// Depth is the number of physical components below "/" of the refused
	// directory, component or link: 0 is "/" itself. It is 0 for a
	// CheckCustodyEntry refusal and for the working directory.
	Depth int
	// ID is the uid or gid of the principal the refusal names; -1 for
	// everyone, for no principal and for an owner the filesystem did not
	// report.
	ID int64
	// Mode is the refused directory's mode for CustodyWriter and
	// CustodyStickyControl, 0 otherwise.
	Mode os.FileMode
	// Kind is what was refused.
	Kind CustodyKind
	// Principal is the class of the principal the refusal names, 0 for none:
	// PrincipalNamedUser for an owner, and for a writer the class its grant
	// came from. A group or everyone writer granted by mode bits is
	// PrincipalOwningGroup or PrincipalEveryone.
	Principal PrincipalClass
	subject   custodySubject
	hint      bool
}

// Error renders the refusal with the subject located by depth. When the Trust
// that made the check had no UIDs and Principal is PrincipalNamedUser, it ends
// with a hint to declare that user as trusted, in words that name no Go field:
// a program that offers Trust.UIDs under its own setting name can test the same
// two conditions and name that setting.
func (e *CustodyError) Error() string {
	msg := ErrNoCustody.Error() + ": " + e.subjectText()
	switch e.Kind {
	case CustodyOwner:
		if e.ID < 0 {
			msg += " has no ownership information"
		} else {
			msg += fmt.Sprintf(" is owned by uid %d rather than the effective uid or root, so its permissions are that user's to change", e.ID)
		}
	case CustodyWriter:
		if e.subject == subjectEntry {
			msg += " is writable by " + e.principalText()
		} else {
			msg += fmt.Sprintf(", mode %#o, can be modified by %s", e.Mode.Perm(), e.principalText())
			if e.Mode&os.ModeSticky != 0 {
				msg += ", and the sticky bit stops another principal renaming the directory away but not creating entries inside it"
			}
		}
	case CustodyStickyControl:
		msg += fmt.Sprintf(", mode %#o, is sticky, but its access-control list lets %s take its ownership or rewrite that list, and either removes the protection the sticky bit was providing",
			e.Mode.Perm(), e.principalText())
	case CustodyLinkOwner:
		msg += fmt.Sprintf(" is owned by uid %d inside a sticky directory others can write, so that user can repoint it at a tree of their choosing", e.ID)
	case CustodyNotDirectory:
		msg += " is not a directory"
	case CustodySymlinkEntry:
		msg += " is a symlink, which will not be executed"
	case CustodyLoop:
		msg += fmt.Sprintf(" has not resolved after %d symbolic links", maxSymlinkHops)
	case CustodyUnreadable:
		msg += " could not be judged"
	case CustodyExamine:
		msg += " could not be examined"
	}
	if e.cause != nil {
		msg += ": " + e.cause.Error()
	}
	if e.hint {
		msg += ". If that user is already privileged on this host, declare the user as trusted"
	}
	return msg
}

func (e *CustodyError) subjectText() string {
	switch e.subject {
	case subjectComponent:
		return fmt.Sprintf("the component at depth %d", e.Depth)
	case subjectLink:
		return fmt.Sprintf("the symlink at depth %d", e.Depth)
	case subjectEntry:
		return "the entry"
	case subjectWorkdir:
		return "the working directory"
	default:
		return fmt.Sprintf("the directory at depth %d", e.Depth)
	}
}

func (e *CustodyError) principalText() string {
	switch e.Principal {
	case PrincipalNamedUser:
		return fmt.Sprintf("uid %d", e.ID)
	case PrincipalNamedGroup, PrincipalOwningGroup:
		return fmt.Sprintf("gid %d", e.ID)
	default:
		return PrincipalEveryone.String()
	}
}

// Unwrap returns ErrNoCustody and the cause, when there is one.
func (e *CustodyError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrNoCustody}
	}
	return []error{ErrNoCustody, e.cause}
}

// maxSymlinkHops is Linux's SYMLOOP_MAX, so a chain the custody walk refuses
// is one open(2) would refuse too.
const maxSymlinkHops = 40

// CheckCustody refuses unless dir (from the working directory when relative)
// and every directory the kernel passes through to reach it, symlink targets
// included and ".." taken from the directory reached, belong to root, the
// effective uid or t.UIDs and no other principal can modify them by mode or
// access-control list. A sticky ancestor is exempt unless its list lets another
// principal take it; a symlink in one others can write must be trusted-owned.
// leafIsRoot denies dir its own exemption. Every refusal wraps ErrNoCustody: an
// empty dir with ErrEmptyPath, the rest, an unreadable list too, as *CustodyError.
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
	if err := checkComponent(w.at, w.euid, false, t); err != nil {
		return err
	}
	w.shared = sharedSticky(w.at, w.euid, t)
	pending := components(dir)
	for len(pending) > 0 {
		next, err := w.step(pending[0])
		if err != nil {
			return err
		}
		pending = append(next, pending[1:]...)
	}
	if leafIsRoot {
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
	at     string
	trust  Trust
	euid   int
	hops   int
	shared bool // at is a sticky directory a stranger can write
}

// step moves through one component, returning the components a symlink's
// target puts in front of the rest of the path.
func (w *walk) step(name string) ([]string, error) {
	if name == ".." {
		w.at = filepath.Dir(w.at)
		w.shared = sharedSticky(w.at, w.euid, w.trust)
		return nil, nil
	}
	next := filepath.Join(w.at, name) // one name, no "..": nothing to clean
	fi, err := lstatFn(next)
	if err != nil {
		return nil, &CustodyError{Kind: CustodyExamine, Depth: depthOf(next), ID: -1, subject: subjectComponent, cause: ReduceOSError(err)}
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		if cerr := checkComponent(next, w.euid, false, w.trust); cerr != nil {
			return nil, cerr
		}
		w.at = next
		w.shared = sharedSticky(w.at, w.euid, w.trust)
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
// creating entries in it.
func checkComponent(path string, euid int, leafIsRoot bool, trust Trust) error {
	depth := depthOf(path)
	fi, err := os.Lstat(path)
	if err != nil {
		return &CustodyError{Kind: CustodyExamine, Depth: depth, ID: -1, subject: subjectComponent, cause: ReduceOSError(err)}
	}
	mode := fi.Mode()
	subject := subjectComponent
	if mode.IsDir() {
		subject = subjectDir
	}
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &CustodyError{Kind: CustodyOwner, Depth: depth, ID: -1, subject: subject}
	}
	if owner := int(stat.Uid); !trust.allowsOwner(owner, euid) {
		return trust.ownerErr(owner, depth, subject, CustodyOwner)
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
	writers, err := writersOf(path, fi, stat)
	if err != nil {
		return &CustodyError{Kind: CustodyUnreadable, Depth: depth, ID: -1, cause: err}
	}
	if stranger, found := trust.firstStranger(writers, euid); found {
		return trust.writerErr(stranger, depth, mode, subjectDir, CustodyWriter)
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
	return &CustodyError{Kind: kind, Depth: depth, Principal: PrincipalNamedUser, ID: uidOf(owner), subject: subject, hint: len(t.UIDs) == 0}
}

// writerErr names p; only a user writer gets the Trust.UIDs hint, since no
// declaration covers a group or everyone.
func (t Trust) writerErr(p principal, depth int, mode os.FileMode, subject custodySubject, kind CustodyKind) error {
	id := uidOf(p.id)
	if p.kind == principalEveryone {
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
