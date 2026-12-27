package filesafe

import (
	"fmt"
	"strings"
)

// Reach reports which principals besides the owner, the uid the object's stat
// names, can reach a data directory or data file, by mode bits or
// access-control list; a named-user entry for that uid is the owner's. A data
// form returns a nil *Reach only when it showed that the owner alone can, and
// a Reach of Kind ReachUnproven when it could not show who can. It never holds
// a path.
type Reach struct {
	// Kind is the kind of object judged, or ReachUnproven when its reach could
	// not be shown.
	Kind ReachKind
	// Principals is every class of principal that can reach it; under
	// ReachUnproven, the classes observed, which need not all grant.
	Principals PrincipalClass
}

func sameReach(a, b *Reach) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Anyone reports whether every user of the machine can reach it, or whether that could
// not be ruled out. It is what a warning about a private file or directory is for: a
// group or a named user is somebody's choice. A nil r is false.
func (r *Reach) Anyone() bool {
	return r != nil && (r.Kind == ReachUnproven || r.Principals&(PrincipalEveryone|PrincipalOtherBits) != 0)
}

// String renders the kind and the classes in words, for a warning.
func (r Reach) String() string {
	if r.Kind == ReachUnproven {
		if r.Principals == 0 {
			return "reach unproven"
		}
		return "reach unproven; observed " + r.Principals.String()
	}
	return r.Kind.String() + " reachable by " + r.Principals.String()
}

// ReachKind is the kind of object a [Reach] describes.
type ReachKind uint8

const (
	// ReachDir is a directory.
	ReachDir ReachKind = iota + 1
	// ReachFile is a regular file.
	ReachFile
	// ReachUnproven is a directory or file whose reach could not be shown, so
	// anyone may reach it: its access-control list could not be read or
	// decoded, its filesystem reports modes it does not enforce (FAT, exFAT,
	// SMB), a mode filesafe set was not stored, the filesystem query did not
	// answer, or the platform reads no list (all but Linux). Principals then
	// holds the classes observed (docs/file-modes.md).
	ReachUnproven
)

// String renders the kind in words.
func (k ReachKind) String() string {
	switch k {
	case ReachDir:
		return "directory"
	case ReachFile:
		return "file"
	case ReachUnproven:
		return "unproven"
	default:
		return fmt.Sprintf("ReachKind(%d)", uint8(k))
	}
}

// PrincipalClass is a set of classes of principal other than the owner, whom
// Reach and ModeTooOpenError each define.
type PrincipalClass uint8

const (
	// PrincipalNamedUser is a user an access-control entry names.
	PrincipalNamedUser PrincipalClass = 1 << iota
	// PrincipalNamedGroup is a group an access-control entry names.
	PrincipalNamedGroup
	// PrincipalOwningGroup is the object's own group: NFSv4 group@, or the
	// POSIX.1e group:: entry.
	PrincipalOwningGroup
	// PrincipalEveryone is NFSv4 everyone@, or the POSIX.1e other:: entry.
	PrincipalEveryone
	// PrincipalGroupBits is the mode's group permission bits, set only where no
	// access-control list was decoded: a decoded list's entries are the whole
	// answer (docs/file-modes.md).
	PrincipalGroupBits
	// PrincipalOtherBits is the mode's other permission bits, by the same rule.
	PrincipalOtherBits
)

var principalClassNames = []struct {
	name string
	c    PrincipalClass
}{
	{"named user", PrincipalNamedUser},
	{"named group", PrincipalNamedGroup},
	{"owning group", PrincipalOwningGroup},
	{"everyone", PrincipalEveryone},
	{"group bits", PrincipalGroupBits},
	{"other bits", PrincipalOtherBits},
}

// String renders the classes in words, comma-separated, "none" for the empty
// set and a hex remainder for bits no class names.
func (c PrincipalClass) String() string {
	if c == 0 {
		return "none"
	}
	var words []string
	rest := c
	for _, n := range principalClassNames {
		if c&n.c != 0 {
			words = append(words, n.name)
			rest &^= n.c
		}
	}
	if rest != 0 {
		words = append(words, fmt.Sprintf("PrincipalClass(%#x)", uint8(rest)))
	}
	return strings.Join(words, ", ")
}
