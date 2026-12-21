package filesafe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// The extended attributes Linux exposes an access-control list through. Only a
// non-trivial list creates one, so an object with none is described by its
// mode.
const (
	xattrPOSIXACL        = "system.posix_acl_access"
	xattrPOSIXDefaultACL = "system.posix_acl_default"
	xattrNFS4ACL         = "system.nfs4_acl"     // the nfs client
	xattrNFS4XDR         = "system.nfs4_acl_xdr" // OpenZFS on Linux
)

// aclWant is the access a question asks about, in each dialect's own bits,
// and where: on the object itself when inherit is 0, else on what a
// directory's entries carrying the NFSv4 inheritance flag inherit hand a new
// child (a POSIX.1e default list hands both kinds the same).
type aclWant struct {
	nfs4    uint32
	inherit uint32
	posix   uint16
}

// inheriting is w asked of what a directory hands a new child of the kind
// flag names.
func (w aclWant) inheriting(flag uint32) aclWant {
	w.inherit = flag
	return w
}

// The three questions the decoder answers. wantControl carries no POSIX bit:
// that dialect cannot grant chmod or chown, which stay with the owner.
var (
	wantWrite   = aclWant{nfs4: nfs4WriteMask, posix: posixPermWrite}
	wantControl = aclWant{nfs4: nfs4ControlMask}
	wantReach   = aclWant{nfs4: ^nfs4TrivialMask, posix: posixPermRWX}
)

// aclDialect is one access-control-list encoding; adding a dialect is adding a
// row to aclDialects.
type aclDialect struct {
	// parse names the principals the list grants any bit of want to; nil is an
	// encoding deliberately not decoded, refused by name (undecodable says
	// why).
	parse       func(blob []byte, stat *syscall.Stat_t, want aclWant) ([]principal, error)
	xattr       string
	undecodable string
	// ceiling sizes the one getxattr read. It must be positive: a zero-length
	// buffer makes getxattr a size probe that answers with a nil error.
	ceiling int
	// controls says the dialect can grant taking the object or rewriting its
	// list.
	controls bool
	// modeFloor says the mode's group and other write bits grant independently
	// of the list. False for POSIX.1e, where the group bits are the list's mask.
	modeFloor bool
	// inherits says the list carries a directory's inheritable entries too;
	// POSIX.1e keeps them in a default list of their own (posixDefaultList).
	inherits bool
}

// aclDialects is every dialect recognised, in probe order. system.nfs4_acl is
// probed although nothing decodes it, so finding one is a named refusal.
var aclDialects = []aclDialect{{
	xattr:   xattrPOSIXACL,
	ceiling: posixACLHeaderSize + posixACLMaxEntries*posixACLEntrySize,
	parse:   parsePOSIXACL,
}, {
	xattr:   xattrNFS4ACL,
	ceiling: nfs4HeaderSize + nfs4MaxACEs*nfs4ACESize,
	// String principals ("root@example.com"), which the fixed-size XDR
	// layout would misread.
	undecodable: "which carries string principals rather than the numeric ids of " + xattrNFS4XDR,
}, {
	xattr:     xattrNFS4XDR,
	ceiling:   nfs4HeaderSize + nfs4MaxACEs*nfs4ACESize,
	parse:     parseNFS4ACL,
	controls:  true,
	modeFloor: true,
	inherits:  true,
}}

// posixDefaultList is the POSIX.1e default list a directory hands what is
// created in it: the access list's layout and rules in another attribute.
var posixDefaultList = aclDialect{
	xattr:   xattrPOSIXDefaultACL,
	ceiling: posixACLHeaderSize + posixACLMaxEntries*posixACLEntrySize,
	parse:   parsePOSIXACL,
}

func init() { validateACLDialects(aclDialects) }

// validateACLDialects panics on a malformed table: the table is a constant of
// the program, so a bad row is a build defect, caught at startup.
func validateACLDialects(dialects []aclDialect) {
	seen := make(map[string]bool, len(dialects))
	for _, d := range dialects {
		switch {
		case d.xattr == "":
			panic("filesafe: an ACL dialect has no attribute name")
		case seen[d.xattr]:
			panic("filesafe: duplicate ACL dialect " + d.xattr)
		case d.ceiling <= 0:
			panic("filesafe: ACL dialect " + d.xattr + " has no ceiling, which would make getxattr a size probe")
		case d.parse == nil && d.undecodable == "":
			panic("filesafe: undecodable ACL dialect " + d.xattr + " does not say why")
		case d.parse != nil && d.undecodable != "":
			panic("filesafe: decodable ACL dialect " + d.xattr + " carries an undecodable reason")
		case d.parse == nil && d.controls:
			panic("filesafe: undecodable ACL dialect " + d.xattr + " claims to report control grants")
		}
		seen[d.xattr] = true
	}
}

// principalKind is what an access-control entry names.
type principalKind uint8

const (
	principalUser principalKind = iota
	principalGroup
	principalOwningGroup
	principalEveryone
)

// principal is an identity an entry grants access to; everyone carries no id,
// and the owning group carries the object's gid.
type principal struct {
	id   int
	kind principalKind
}

// class is the PrincipalClass p belongs to.
func (p principal) class() PrincipalClass {
	switch p.kind {
	case principalUser:
		return PrincipalNamedUser
	case principalGroup:
		return PrincipalNamedGroup
	case principalOwningGroup:
		return PrincipalOwningGroup
	default:
		return PrincipalEveryone
	}
}

// POSIX.1e access ACL layout, little-endian kernel ABI
// (include/uapi/linux/posix_acl_xattr.h): a version word, then 8-byte entries.
const (
	posixACLVersion    = 2
	posixACLHeaderSize = 4
	posixACLEntrySize  = 8
	posixACLMaxEntries = 4096 // a sanity bound; real ACLs hold a handful
)

// POSIX.1e entry tags and permission bits.
const (
	posixTagUserObj  uint16 = 0x01
	posixTagUser     uint16 = 0x02
	posixTagGroupObj uint16 = 0x04
	posixTagGroup    uint16 = 0x08
	posixTagMask     uint16 = 0x10
	posixTagOther    uint16 = 0x20

	posixPermWrite uint16 = 0x02
	posixPermRWX   uint16 = 0x07
)

// NFSv4 ACL as OpenZFS serves it in system.nfs4_acl_xdr: big-endian XDR, a
// flags word, an entry count, then 20-byte entries {type, flag, whoIsSpecial,
// accessMask, id}. Confirmed against ZFS samples (acl_golden_linux_test.go).
const (
	nfs4HeaderSize = 8
	nfs4ACESize    = 20
	nfs4MaxACEs    = 4096
)

// NFSv4 entry types, flags, special principals and access-mask bits
// (RFC 7530 section 6.2.1).
const (
	nfs4TypeAllow uint32 = 0
	nfs4TypeDeny  uint32 = 1
	nfs4TypeAudit uint32 = 2
	nfs4TypeAlarm uint32 = 3

	nfs4FlagFileInherit      uint32 = 0x0001
	nfs4FlagDirectoryInherit uint32 = 0x0002
	nfs4FlagInheritOnly      uint32 = 0x0008
	nfs4FlagIdentifierGroup  uint32 = 0x0040
	nfs4FlagInherited        uint32 = 0x0080

	// The only discriminator that makes an entry's id a special principal.
	nfs4WhoIsSpecial uint32 = 1

	nfs4WhoOwner    uint32 = 1
	nfs4WhoGroup    uint32 = 2
	nfs4WhoEveryone uint32 = 3

	nfs4WriteData      uint32 = 0x00000002
	nfs4AppendData     uint32 = 0x00000004
	nfs4ReadNamedAttrs uint32 = 0x00000008
	nfs4DeleteChild    uint32 = 0x00000040
	nfs4ReadAttributes uint32 = 0x00000080
	nfs4Delete         uint32 = 0x00010000
	nfs4ReadACL        uint32 = 0x00020000
	nfs4WriteACL       uint32 = 0x00040000
	nfs4WriteOwner     uint32 = 0x00080000
	nfs4Synchronize    uint32 = 0x00100000
)

// nfs4WriteMask is every grant that changes what an object is. WRITE_ACL and
// WRITE_OWNER are in it because either lets a principal grant itself the rest;
// timestamps and named attributes are out, since neither replaces a file.
const nfs4WriteMask = nfs4WriteData | nfs4AppendData | nfs4DeleteChild |
	nfs4Delete | nfs4WriteACL | nfs4WriteOwner

// nfs4ControlMask is what dismantles a sticky ancestor's protection. Not
// DELETE_CHILD: Linux (fs/namei.c check_sticky) and OpenZFS
// (zfs_zaccess_delete) apply the sticky rule whatever the list grants, and ZFS
// adds DELETE_CHILD to every mode-derived write grant on a directory.
const nfs4ControlMask = nfs4WriteACL | nfs4WriteOwner

// nfs4TrivialMask is the grant OpenZFS gives group@ and everyone@ on an object
// whose mode grants them nothing (0x00120088). It reads only metadata, so an
// entry granting no more than it counts as no access.
const nfs4TrivialMask = nfs4ReadNamedAttrs | nfs4ReadAttributes | nfs4ReadACL | nfs4Synchronize

// errACLUnreadable reports a list that is present but could not be evaluated,
// which the custody judge refuses and a reach reports as unproven.
var errACLUnreadable = errors.New("the access-control list could not be evaluated")

// errACLDialectUnsupported reports a list in a dialect this package does not
// decode.
var errACLDialectUnsupported = fmt.Errorf("%w: the dialect is not one this parser can decode", errACLUnreadable)

// xattrRead reads one extended attribute of an object already chosen, by path
// or by descriptor, into dest.
type xattrRead func(attr string, dest []byte) (int, error)

// getxattrFn and fgetxattrFn are replaced in tests: no unprivileged test can
// mount a filesystem serving an NFSv4 list.
var (
	getxattrFn  = syscall.Getxattr
	fgetxattrFn = fgetxattr
)

// fgetxattr is fgetxattr(2), which package syscall does not export.
func fgetxattr(fd int, attr string, dest []byte) (int, error) {
	name, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return 0, err
	}
	var buf unsafe.Pointer
	if len(dest) > 0 {
		buf = unsafe.Pointer(&dest[0])
	}
	n, _, errno := syscall.Syscall6(syscall.SYS_FGETXATTR, uintptr(fd),
		uintptr(unsafe.Pointer(name)), uintptr(buf), uintptr(len(dest)), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}

// readACLPath reads the list path carries, following nothing: path is a
// physical path the custody walk has already reached.
func readACLPath(path string) (*aclDialect, []byte, error) {
	return readACL(func(attr string, dest []byte) (int, error) {
		return getxattrFn(path, attr, dest)
	})
}

// readACL returns the first list read finds, or a nil dialect when there is
// none (noList).
func readACL(read xattrRead) (*aclDialect, []byte, error) {
	for i := range aclDialects {
		dialect := &aclDialects[i]
		found, readErr := getxattrAll(read, dialect)
		switch {
		case readErr == nil && dialect.parse == nil:
			return nil, nil, fmt.Errorf("%w: the object holds %s, %s. Remove the list, or serve it over a filesystem that exposes %s",
				errACLDialectUnsupported, dialect.xattr, dialect.undecodable, xattrNFS4XDR)
		case readErr == nil:
			return dialect, found, nil
		case noList(readErr):
			continue
		default:
			return nil, nil, fmt.Errorf("%w: reading %s: %w", errACLUnreadable, dialect.xattr, readErr)
		}
	}
	return nil, nil, nil
}

// noList reports a read that found no list: only ENODATA, ENOTSUP and
// EOPNOTSUPP mean that, and any other error, ENOSYS from a seccomp filter
// included, says nothing about the object.
func noList(err error) bool {
	return errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP)
}

// heirsOf returns the principals a directory's inheritable entries grant any
// bit of want to, on a new file and on a new directory, the owner entries
// left out. An NFSv4 list carries them in the access list already read
// (access, blob); otherwise read reads the POSIX.1e default list once.
func heirsOf(access *aclDialect, blob []byte, read xattrRead, stat *syscall.Stat_t, want aclWant) (files, dirs []principal, err error) {
	list := access
	if access == nil || !access.inherits {
		list = &posixDefaultList
		blob, err = getxattrAll(read, list)
		switch {
		case noList(err):
			return nil, nil, nil
		case err != nil:
			return nil, nil, fmt.Errorf("%w: reading %s: %w", errACLUnreadable, list.xattr, err)
		}
	}
	if files, err = parseDialect(list, blob, stat, want.inheriting(nfs4FlagFileInherit)); err != nil {
		return nil, nil, err
	}
	dirs, err = parseDialect(list, blob, stat, want.inheriting(nfs4FlagDirectoryInherit))
	return files, dirs, err
}

// getxattrAll reads a list in one call, into a buffer the size of the largest
// list the parser accepts. A size probe then a read is not atomic, and a
// principal holding WRITE_ACL can shrink or drop its own grant in between.
// ERANGE and an empty value are refusals for the same reason.
func getxattrAll(read xattrRead, dialect *aclDialect) ([]byte, error) {
	attr := dialect.xattr
	buf := make([]byte, dialect.ceiling)
	n, err := read(attr, buf)
	switch {
	case errors.Is(err, syscall.ERANGE):
		return nil, fmt.Errorf("%s is longer than the %d bytes this parser would accept: %w", attr, len(buf), err)
	case err != nil:
		return nil, err
	case n <= 0:
		return nil, fmt.Errorf("%s is present but %d bytes long, which is not a list this parser can read", attr, n)
	case n > len(buf):
		return nil, fmt.Errorf("%s answered %d bytes into a %d byte buffer, which is the size-probe reply rather than a list", attr, n, len(buf))
	}
	return buf[:n], nil
}

// writersOf returns every principal but the owner entry (user::, owner@) that
// can modify path; a named user is returned whatever uid it names. With no
// list, or under NFSv4, the mode's group and other write bits grant too.
// Under POSIX.1e the list alone answers: the mode's group field is the list's
// mask, not a grant, and reading it as one names a group the list denies.
func writersOf(path string, fi os.FileInfo, stat *syscall.Stat_t) ([]principal, error) {
	writers, _, err := listWriters(path, fi, stat, false)
	return writers, err
}

// listWriters is writersOf and, when inherit is set, the principals path's
// inheritable entries hand write or control to on what is created in it
// (heirsOf, no mode floor: a new entry's mode is its creator's), both from
// one read of each list.
func listWriters(path string, fi os.FileInfo, stat *syscall.Stat_t, inherit bool) (writers, heirs []principal, err error) {
	read := func(attr string, dest []byte) (int, error) { return getxattrFn(path, attr, dest) }
	dialect, blob, err := readACL(read)
	if err != nil {
		return nil, nil, err
	}
	if dialect == nil || dialect.modeFloor {
		perm := fi.Mode().Perm()
		if perm&0o020 != 0 {
			writers = append(writers, principal{kind: principalOwningGroup, id: int(stat.Gid)})
		}
		if perm&0o002 != 0 {
			writers = append(writers, principal{kind: principalEveryone})
		}
	}
	if dialect != nil {
		listed, parseErr := parseDialect(dialect, blob, stat, wantWrite)
		if parseErr != nil {
			return nil, nil, parseErr
		}
		writers = append(writers, listed...)
	}
	if !inherit {
		return writers, nil, nil
	}
	files, dirs, err := heirsOf(dialect, blob, read, stat, wantWrite)
	if err != nil {
		return nil, nil, err
	}
	return writers, append(files, dirs...), nil
}

// parseDialect runs dialect's parser, naming the attribute a failure came
// from.
func parseDialect(dialect *aclDialect, blob []byte, stat *syscall.Stat_t, want aclWant) ([]principal, error) {
	out, err := dialect.parse(blob, stat, want)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errACLUnreadable, dialect.xattr, err)
	}
	return out, nil
}

// controllersOf returns every principal that can take path's ownership or
// rewrite its list. Only NFSv4 can grant either.
func controllersOf(path string, stat *syscall.Stat_t) ([]principal, error) {
	dialect, blob, err := readACLPath(path)
	if err != nil || dialect == nil || !dialect.controls {
		return nil, err
	}
	return parseDialect(dialect, blob, stat, wantControl)
}

const readsLists = true

// fileACLReach returns the classes of principal the lists of f's object grant
// more than the trivial metadata reads to, leaving out the owner entries and
// a named user equal to owner: on the object, with whether it decoded a list
// there, and, for a directory, on what is created in it (heirsOf). It reads
// no mode bits. A list it cannot read or decode is an error wrapping
// errACLUnreadable, beside what the lists read before it showed. f must not
// be an O_PATH descriptor, which fgetxattr refuses with EBADF.
func fileACLReach(f *os.File, fi os.FileInfo, owner int) (r aclReach, err error) {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return aclReach{}, fmt.Errorf("%w: the filesystem reported no ownership information", errACLUnreadable)
	}
	ctlErr := withFD(f, func(fd int) error {
		r, err = listReach(func(attr string, dest []byte) (int, error) {
			return fgetxattrFn(fd, attr, dest)
		}, stat, owner, fi.IsDir())
		return nil
	})
	if ctlErr != nil {
		return aclReach{}, fmt.Errorf("%w: %w", errACLUnreadable, ctlErr)
	}
	return r, err
}

// listReach is fileACLReach on the lists read reads.
func listReach(read xattrRead, stat *syscall.Stat_t, owner int, dir bool) (aclReach, error) {
	var r aclReach
	dialect, blob, err := readACL(read)
	if err != nil {
		return r, err
	}
	if dialect != nil {
		ps, parseErr := parseDialect(dialect, blob, stat, wantReach)
		if parseErr != nil {
			return r, parseErr
		}
		r.own, r.decoded = reachClasses(ps, owner), true
	}
	if !dir {
		return r, nil
	}
	files, dirs, err := heirsOf(dialect, blob, read, stat, wantReach)
	if err != nil {
		return r, err
	}
	r.files, r.dirs = reachClasses(files, owner), reachClasses(dirs, owner)
	return r, nil
}

// reachClasses folds ps into a PrincipalClass, leaving out a named user equal
// to owner, who is the owner by another name.
func reachClasses(ps []principal, owner int) PrincipalClass {
	var c PrincipalClass
	for _, p := range ps {
		if p.kind == principalUser && p.id == owner {
			continue
		}
		c |= p.class()
	}
	return c
}

// parsePOSIXACL returns the principals but user:: that a POSIX.1e access list
// grants any bit of want.posix to. The mask caps named users and groups and
// the owning group; it does not cap other.
func parsePOSIXACL(blob []byte, stat *syscall.Stat_t, want aclWant) ([]principal, error) {
	entries, err := decodePOSIXACL(blob)
	if err != nil {
		return nil, err
	}
	mask, err := posixMask(entries)
	if err != nil {
		return nil, err
	}
	var out []principal
	for _, e := range entries {
		if e.tag == posixTagOther {
			if e.perm&want.posix != 0 {
				out = append(out, principal{kind: principalEveryone})
			}
			continue
		}
		if e.perm&mask&want.posix == 0 {
			continue
		}
		switch e.tag {
		case posixTagUser:
			out = append(out, principal{kind: principalUser, id: int(e.id)})
		case posixTagGroup:
			out = append(out, principal{kind: principalGroup, id: int(e.id)})
		case posixTagGroupObj:
			out = append(out, principal{kind: principalOwningGroup, id: int(stat.Gid)})
		}
	}
	return out, nil
}

// posixMask returns the list's mask, or every bit when it has none. A second
// mask is refused: picking either one could hide a named writer.
func posixMask(entries []posixEntry) (uint16, error) {
	mask := uint16(0xFFFF)
	seen := false
	for _, e := range entries {
		if e.tag != posixTagMask {
			continue
		}
		if seen {
			return 0, errors.New("the list carries more than one mask entry")
		}
		mask, seen = e.perm, true
	}
	return mask, nil
}

// decodePOSIXACL refuses any shape but a version word and whole, known entries,
// since a short read would under-report writers.
func decodePOSIXACL(blob []byte) ([]posixEntry, error) {
	if len(blob) < posixACLHeaderSize {
		return nil, fmt.Errorf("%d bytes is shorter than the %d byte header", len(blob), posixACLHeaderSize)
	}
	if v := binary.LittleEndian.Uint32(blob[:posixACLHeaderSize]); v != posixACLVersion {
		return nil, fmt.Errorf("unsupported version %d", v)
	}
	body := blob[posixACLHeaderSize:]
	if len(body)%posixACLEntrySize != 0 {
		return nil, fmt.Errorf("%d bytes of entries is not a multiple of %d", len(body), posixACLEntrySize)
	}
	count := len(body) / posixACLEntrySize
	if count > posixACLMaxEntries {
		return nil, fmt.Errorf("%d entries is over the %d limit", count, posixACLMaxEntries)
	}
	out := make([]posixEntry, 0, count)
	for i := range count {
		raw := body[i*posixACLEntrySize : (i+1)*posixACLEntrySize]
		e := posixEntry{
			tag:  binary.LittleEndian.Uint16(raw[0:2]),
			perm: binary.LittleEndian.Uint16(raw[2:4]),
			id:   binary.LittleEndian.Uint32(raw[4:8]),
		}
		switch e.tag {
		case posixTagUserObj, posixTagUser, posixTagGroupObj, posixTagGroup,
			posixTagMask, posixTagOther:
		default:
			return nil, fmt.Errorf("unknown entry tag %#x", e.tag)
		}
		out = append(out, e)
	}
	if err := requirePOSIXTriple(out); err != nil {
		return nil, err
	}
	return out, nil
}

// requirePOSIXTriple refuses a list without exactly one user::, group:: and
// other:: entry. No mode floor applies under POSIX.1e, so a list missing
// group:: or other:: would answer nobody for a principal that has access.
func requirePOSIXTriple(entries []posixEntry) error {
	for _, required := range []struct {
		name string
		tag  uint16
	}{
		{"user::", posixTagUserObj},
		{"group::", posixTagGroupObj},
		{"other::", posixTagOther},
	} {
		n := 0
		for _, e := range entries {
			if e.tag == required.tag {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("the list carries %d %s entries rather than exactly one", n, required.name)
		}
	}
	return nil
}

// posixEntry is one decoded POSIX.1e entry.
type posixEntry struct {
	id   uint32
	tag  uint16
	perm uint16
}

// nfs4Entry is one decoded NFSv4 entry.
type nfs4Entry struct {
	aceType, flag, special, mask, id uint32
}

// decodeNFS4ACL refuses any shape but a header and exactly the entries its
// count names, since a short read would under-report principals.
func decodeNFS4ACL(blob []byte) ([]nfs4Entry, error) {
	if len(blob) < nfs4HeaderSize {
		return nil, fmt.Errorf("%d bytes is shorter than the %d byte header", len(blob), nfs4HeaderSize)
	}
	count := binary.BigEndian.Uint32(blob[4:8])
	if count > nfs4MaxACEs {
		return nil, fmt.Errorf("%d entries is over the %d limit", count, nfs4MaxACEs)
	}
	body := blob[nfs4HeaderSize:]
	if need := int(count) * nfs4ACESize; len(body) != need {
		return nil, fmt.Errorf("%d entries need %d bytes of body, got %d", count, need, len(body))
	}
	out := make([]nfs4Entry, 0, count)
	for i := range int(count) {
		raw := body[i*nfs4ACESize : (i+1)*nfs4ACESize]
		out = append(out, nfs4Entry{
			aceType: binary.BigEndian.Uint32(raw[0:4]),
			flag:    binary.BigEndian.Uint32(raw[4:8]),
			special: binary.BigEndian.Uint32(raw[8:12]),
			mask:    binary.BigEndian.Uint32(raw[12:16]),
			id:      binary.BigEndian.Uint32(raw[16:20]),
		})
	}
	return out, nil
}

// parseNFS4ACL returns the principals an ALLOW entry grants any bit of
// want.nfs4 to, other than owner@. DENY can only subtract and AUDIT and ALARM
// grant nothing, so a count of what a child inherits stays conservative; an
// unknown type or discriminator is refused, since skipping it could drop a
// principal. An INHERIT_ONLY entry does not apply to the object itself; with
// want.inherit set, only an entry carrying that flag counts, inherit-only or
// not, and NO_PROPAGATE_INHERIT does not stop its grant to the immediate
// child.
func parseNFS4ACL(blob []byte, stat *syscall.Stat_t, want aclWant) ([]principal, error) {
	entries, err := decodeNFS4ACL(blob)
	if err != nil {
		return nil, err
	}
	var out []principal
	for i, e := range entries {
		switch e.aceType {
		case nfs4TypeAllow:
		case nfs4TypeDeny, nfs4TypeAudit, nfs4TypeAlarm:
			continue
		default:
			return nil, fmt.Errorf("entry %d carries unknown type %d", i, e.aceType)
		}
		applies := e.flag&nfs4FlagInheritOnly == 0
		if want.inherit != 0 {
			applies = e.flag&want.inherit != 0
		}
		if !applies || e.mask&want.nfs4 == 0 {
			continue
		}
		switch {
		case e.special == 0:
			kind := principalUser
			if e.flag&nfs4FlagIdentifierGroup != 0 {
				kind = principalGroup
			}
			out = append(out, principal{kind: kind, id: int(e.id)})
		case e.special != nfs4WhoIsSpecial:
			return nil, fmt.Errorf("entry %d carries unknown whoIsSpecial %d", i, e.special)
		case e.id == nfs4WhoOwner:
		case e.id == nfs4WhoGroup:
			out = append(out, principal{kind: principalOwningGroup, id: int(stat.Gid)})
		case e.id == nfs4WhoEveryone:
			out = append(out, principal{kind: principalEveryone})
		default:
			return nil, fmt.Errorf("entry %d names unknown special principal %d", i, e.id)
		}
	}
	return out, nil
}

// fsetxattrFn and fremovexattrFn are replaced in tests, which record what a
// drop writes without a filesystem that serves the list.
var (
	fsetxattrFn    = fsetxattr
	fremovexattrFn = fremovexattr
)

// fsetxattr is fsetxattr(2), which package syscall does not export.
func fsetxattr(fd int, attr string, value []byte) error {
	name, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return err
	}
	var buf unsafe.Pointer
	if len(value) > 0 {
		buf = unsafe.Pointer(&value[0])
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_FSETXATTR, uintptr(fd),
		uintptr(unsafe.Pointer(name)), uintptr(buf), uintptr(len(value)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// fremovexattr is fremovexattr(2), which package syscall does not export.
func fremovexattr(fd int, attr string) error {
	name, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_FREMOVEXATTR, uintptr(fd), uintptr(unsafe.Pointer(name)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// dropInheritedACL leaves the object f is open on, which this package just
// created, with no list beyond its mode, and reports whether it changed one:
// a directory's POSIX.1e default list and a POSIX.1e access list are removed,
// and an NFSv4 list holding more than the trivial list nfs4TrivialList builds
// becomes that list, which the next fchmod recomputes (measured on OpenZFS,
// aclmode=passthrough). An access list it cannot read or decode, or whose
// change gets EPERM, is left for the reach; any other failure is returned.
func dropInheritedACL(f *os.File, dir bool) (dropped bool, err error) {
	err = withFD(f, func(fd int) error {
		if dir {
			removed, rerr := removeACLAttr(fd, xattrPOSIXDefaultACL)
			if rerr != nil {
				return rerr
			}
			dropped = removed
		}
		dialect, blob, rerr := readACL(func(attr string, dest []byte) (int, error) {
			return fgetxattrFn(fd, attr, dest)
		})
		if rerr != nil || dialect == nil {
			return nil
		}
		changed, cerr := resetAccessList(fd, dialect, blob)
		dropped = dropped || changed
		if errors.Is(cerr, syscall.EPERM) {
			return nil
		}
		return cerr
	})
	return dropped, err
}

// resetAccessList removes or rewrites the access list blob of dialect on fd
// as dropInheritedACL describes, and reports whether it changed it. A list
// it cannot decode is left as it is.
func resetAccessList(fd int, dialect *aclDialect, blob []byte) (bool, error) {
	if dialect.xattr == xattrPOSIXACL {
		return removeACLAttr(fd, xattrPOSIXACL)
	}
	trivial, reset, err := nfs4TrivialList(blob)
	if err != nil || !reset {
		return false, nil
	}
	if err := fsetxattrFn(fd, dialect.xattr, trivial); err != nil {
		return false, err
	}
	return true, nil
}

// removeACLAttr removes attr from fd and reports whether it was there. The
// size probe comes first because Linux answers success to removing a POSIX.1e
// list the object does not hold.
func removeACLAttr(fd int, attr string) (bool, error) {
	n, err := fgetxattrFn(fd, attr, nil)
	switch {
	case noList(err):
		return false, nil
	case err != nil:
		return false, err
	case n <= 0:
		return false, nil
	}
	switch err := fremovexattrFn(fd, attr); {
	case errors.Is(err, syscall.ENODATA):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// nfs4TrivialList returns the trivial list for blob's object, owner@ keeping
// the access it has, and whether blob holds more than that: a named principal,
// an entry other than ALLOW, or an inheritable or inherited entry. The access
// owner@ has counts inherited entries, since a create under an inheriting
// parent may hold only those, and skips inherit-only ones, which grant
// nothing on the object.
func nfs4TrivialList(blob []byte) (list []byte, reset bool, err error) {
	entries, err := decodeNFS4ACL(blob)
	if err != nil {
		return nil, false, err
	}
	const inheritance = nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly | nfs4FlagInherited
	var ownerMask uint32
	for _, e := range entries {
		allow := e.aceType == nfs4TypeAllow && e.special == nfs4WhoIsSpecial
		if allow && e.id == nfs4WhoOwner && e.flag&nfs4FlagInheritOnly == 0 {
			ownerMask |= e.mask
		}
		if !allow || e.flag&inheritance != 0 {
			reset = true
		}
	}
	if !reset {
		return nil, false, nil
	}
	list = binary.BigEndian.AppendUint32(nil, 0)
	list = binary.BigEndian.AppendUint32(list, 3)
	for _, e := range []nfs4Entry{
		{aceType: nfs4TypeAllow, special: nfs4WhoIsSpecial, mask: ownerMask, id: nfs4WhoOwner},
		{aceType: nfs4TypeAllow, flag: nfs4FlagIdentifierGroup, special: nfs4WhoIsSpecial, mask: nfs4TrivialMask, id: nfs4WhoGroup},
		{aceType: nfs4TypeAllow, special: nfs4WhoIsSpecial, mask: nfs4TrivialMask, id: nfs4WhoEveryone},
	} {
		for _, field := range []uint32{e.aceType, e.flag, e.special, e.mask, e.id} {
			list = binary.BigEndian.AppendUint32(list, field)
		}
	}
	return list, true, nil
}

// withFD runs fn on f's descriptor.
func withFD(f *os.File, fn func(fd int) error) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var fnErr error
	if err := conn.Control(func(fd uintptr) { fnErr = fn(int(fd)) }); err != nil {
		return err
	}
	return fnErr
}
