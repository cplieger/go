package filesafe

import (
	"fmt"
	"strings"
)

// Reach reports which principals besides the owner can reach a data
// directory or data file, by mode bits or access-control list. A data form
// returns a nil *Reach when only the owner can. It never holds a path.
type Reach struct {
	// Kind is the kind of object judged.
	Kind ReachKind
	// Principals is every class of principal that can reach it.
	Principals PrincipalClass
}

// String renders the kind and the classes in words, for a warning.
func (r Reach) String() string {
	return r.Kind.String() + " reachable by " + r.Principals.String()
}

// ReachKind is the kind of object a [Reach] describes.
type ReachKind uint8

const (
	// ReachDir is a directory.
	ReachDir ReachKind = iota + 1
	// ReachFile is a regular file.
	ReachFile
)

// String renders the kind in words.
func (k ReachKind) String() string {
	switch k {
	case ReachDir:
		return "directory"
	case ReachFile:
		return "file"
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
