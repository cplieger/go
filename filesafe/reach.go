package filesafe

import (
	"fmt"
	"strings"
)

// Reach reports which principals besides the owner can reach a data
// directory or data file, by mode bits or access-control list. A data form
// returns a nil *Reach only when it showed that the owner alone can, and a
// Reach of Kind ReachUnproven when it could not show who can. It never holds
// a path.
type Reach struct {
	// Kind is the kind of object judged.
	Kind ReachKind
	// Principals is every class of principal that can reach it.
	Principals PrincipalClass
}

// String renders the kind and the classes in words, for a warning.
func (r Reach) String() string {
	if r.Kind == ReachUnproven {
		if r.Principals == 0 {
			return "reach unproven"
		}
		return "reach unproven; reachable at least by " + r.Principals.String()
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
	// decoded (a string-principal NFSv4 list, or a read the kernel or a
	// seccomp filter refused), its filesystem reports modes it does not
	// enforce (FAT, exFAT, SMB), the 0700 set on a directory EnsureDataDir
	// created or the mode a WithDataMode write set was not stored, or the
	// filesystem query did not answer.
	// Principals then holds the classes that could be shown.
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

// PrincipalClass is a set of classes of principal other than the owner. A
// named user equal to the effective uid is the owner and belongs to no class.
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
	// PrincipalModeBits is the mode's group or other permission bits.
	PrincipalModeBits
)

var principalClassNames = []struct {
	name string
	c    PrincipalClass
}{
	{"named user", PrincipalNamedUser},
	{"named group", PrincipalNamedGroup},
	{"owning group", PrincipalOwningGroup},
	{"everyone", PrincipalEveryone},
	{"mode bits", PrincipalModeBits},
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
