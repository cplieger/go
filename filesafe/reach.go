package filesafe

import (
	"fmt"
	"strings"
)

// Reach reports which principals besides the owner, the uid the object's stat
// names, can reach a data directory or data file, by mode bits or
// access-control list, and, for a directory, which ones its inheritable
// entries hand what is created in it; a named-user entry for that uid is the
// owner's. A data form returns a nil *Reach only when it showed that nothing
// reaches beyond the owner, and a Reach of Kind ReachUnproven when it could
// not show who can. It never holds a path.
type Reach struct {
	// Kind is the kind of object judged, or ReachUnproven when its reach could
	// not be shown.
	Kind ReachKind
	// Principals is every class of principal that can reach the object itself;
	// under ReachUnproven, the classes observed, which need not all grant.
	Principals PrincipalClass
	// FileInheritance is every class a directory's inheritable entries grant
	// on a regular file created in it; 0 on a file and off Linux
	// (docs/file-modes.md).
	FileInheritance PrincipalClass
	// DirInheritance is every class they grant on a directory created in it,
	// by the same rules.
	DirInheritance PrincipalClass
}

// aclReach is what an object's decoded lists grant beyond its owner: own on
// the object itself, decoded saying a list was read there, and, on a
// directory, files and dirs on what is created in it.
type aclReach struct {
	own, files, dirs PrincipalClass
	decoded          bool
}

func sameReach(a, b *Reach) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// String renders the kind and each set of classes that is not empty in
// words, for a warning.
func (r Reach) String() string {
	var parts []string
	switch {
	case r.Kind == ReachUnproven && r.Principals == 0:
		parts = append(parts, "reach unproven")
	case r.Kind == ReachUnproven:
		parts = append(parts, "reach unproven; observed "+r.Principals.String())
	case r.Principals != 0 || r.FileInheritance|r.DirInheritance == 0:
		parts = append(parts, r.Kind.String()+" reachable by "+r.Principals.String())
	}
	if r.FileInheritance != 0 {
		parts = append(parts, "new files reachable by "+r.FileInheritance.String())
	}
	if r.DirInheritance != 0 {
		parts = append(parts, "new directories reachable by "+r.DirInheritance.String())
	}
	return strings.Join(parts, "; ")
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
