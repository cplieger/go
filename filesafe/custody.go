package filesafe

import (
	"errors"
	"fmt"
	"os"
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
	// CustodyStickyControl is a sticky directory judged with the sticky
	// exemption (one the walk passes, or the destination without leafIsRoot)
	// whose access-control list lets an untrusted principal take its ownership
	// or rewrite that list, either of which removes the sticky bit's protection.
	CustodyStickyControl
	// CustodyLinkOwner is a symlink on the path whose owner is untrusted while
	// its directory is a sticky one others can write or one whose sharing could
	// not be read, so its owner can repoint it; or a symlink whose owner could
	// not be read (ID -1).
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
	// CustodyInheritedWriter is a directory judged as the root of what the
	// caller creates (leafIsRoot) whose inheritable access-control entries
	// hand another principal write or control on the files or directories
	// created in it. ID is -1 for the owning group and everyone.
	CustodyInheritedWriter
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
	case CustodyInheritedWriter:
		return "inherited writer"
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
	// everyone, for no principal, for an owner the filesystem did not report
	// and for an inherited owning group, which is the new entry's.
	ID int64
	// Mode is the refused directory's mode for CustodyWriter,
	// CustodyStickyControl and CustodyInheritedWriter, 0 otherwise.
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
	msg := ErrNoCustody.Error() + ": " + e.subjectText() + e.kindText()
	if e.cause != nil {
		msg += ": " + e.cause.Error()
	}
	if e.hint {
		msg += ". If that user is already privileged on this host, declare the user as trusted"
	}
	return msg
}

func (e *CustodyError) kindText() string {
	switch e.Kind {
	case CustodyOwner:
		if e.ID < 0 {
			return " has no ownership information"
		}
		return fmt.Sprintf(" is owned by uid %d rather than the effective uid or root, so its permissions are that user's to change", e.ID)
	case CustodyWriter:
		if e.subject == subjectEntry {
			return " is writable by " + e.principalText()
		}
		msg := fmt.Sprintf(", mode %#o, can be modified by %s", e.Mode.Perm(), e.principalText())
		if e.Mode&os.ModeSticky != 0 {
			msg += ", and the sticky bit stops another principal renaming the directory away but not creating entries inside it"
		}
		return msg
	case CustodyInheritedWriter:
		return fmt.Sprintf(", mode %#o, lets %s modify what is created in it through an inheritable access-control entry", e.Mode.Perm(), e.principalText())
	case CustodyStickyControl:
		return fmt.Sprintf(", mode %#o, is sticky, but its access-control list lets %s take its ownership or rewrite that list, and either removes the protection the sticky bit was providing",
			e.Mode.Perm(), e.principalText())
	case CustodyLinkOwner:
		return fmt.Sprintf(" is owned by uid %d inside a sticky directory others can write, so that user can repoint it at a tree of their choosing", e.ID)
	case CustodyNotDirectory:
		return " is not a directory"
	case CustodySymlinkEntry:
		return " is a symlink, which will not be executed"
	case CustodyLoop:
		return fmt.Sprintf(" has not resolved after %d symbolic links", maxSymlinkHops)
	case CustodyUnreadable:
		return " could not be judged"
	case CustodyExamine:
		return " could not be examined"
	}
	return ""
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
	case PrincipalOwningGroup:
		if e.ID < 0 {
			return "the owning group"
		}
		return fmt.Sprintf("gid %d", e.ID)
	case PrincipalNamedGroup:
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
