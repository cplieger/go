package filesafe

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// buildNFS4List renders entries, each {type, flag, whoIsSpecial, mask, id}, in
// the system.nfs4_acl_xdr layout.
func buildNFS4List(entries ...[5]uint32) []byte {
	blob := binary.BigEndian.AppendUint32(nil, 0)
	blob = binary.BigEndian.AppendUint32(blob, uint32(len(entries)))
	for _, e := range entries {
		for _, field := range e {
			blob = binary.BigEndian.AppendUint32(blob, field)
		}
	}
	return blob
}

// The entries OpenZFS writes on a new 0600 file or 0700 directory.
var (
	zfsOwnerFull       = [5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, 0x001f01ff, nfs4WhoOwner}
	zfsGroupTrivial    = [5]uint32{nfs4TypeAllow, nfs4FlagIdentifierGroup, nfs4WhoIsSpecial, nfs4TrivialMask, nfs4WhoGroup}
	zfsEveryoneTrivial = [5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4TrivialMask, nfs4WhoEveryone}
)

// serveFile answers one attribute name with blob and ENODATA for every other,
// in fgetxattrFn's shape.
func serveFile(attr string, blob []byte) func(int, string, []byte) (int, error) {
	path := serveOne(attr, blob)
	return func(_ int, name string, dest []byte) (int, error) { return path("", name, dest) }
}

func TestNFS4TrivialMaskIsZFSsTrivialGrant(t *testing.T) {
	if nfs4TrivialMask != 0x00120088 {
		t.Errorf("nfs4TrivialMask = %#x, want 0x00120088, the grant OpenZFS gives group@ and everyone@ on a 0600 file", nfs4TrivialMask)
	}
}

// TestParseNFS4ACLReachMask pins which entries count as reach: anything past
// the trivial metadata reads, on an entry that applies to the object.
func TestParseNFS4ACLReachMask(t *testing.T) {
	const owner = 1000
	tests := map[string]struct {
		entries [][5]uint32
		want    PrincipalClass
	}{
		"the list ZFS writes on a new private file": {
			entries: [][5]uint32{zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial},
		},
		"group@ and everyone@ with read and execute (0x1200a9)": {
			entries: [][5]uint32{
				zfsOwnerFull,
				{nfs4TypeAllow, nfs4FlagIdentifierGroup, nfs4WhoIsSpecial, 0x001200a9, nfs4WhoGroup},
				{nfs4TypeAllow, 0, nfs4WhoIsSpecial, 0x001200a9, nfs4WhoEveryone},
			},
			want: PrincipalOwningGroup | PrincipalEveryone,
		},
		"an inherit-only named user grants nothing on the object": {
			entries: [][5]uint32{zfsOwnerFull, {nfs4TypeAllow, 0x3 | nfs4FlagInheritOnly, 0, 0x7, 4242}},
		},
		"an inheritable named user that also applies": {
			entries: [][5]uint32{zfsOwnerFull, {nfs4TypeAllow, 0x3, 0, 0x1, 4242}},
			want:    PrincipalNamedUser,
		},
		"a named user equal to the owner's uid is the owner": {
			entries: [][5]uint32{zfsOwnerFull, {nfs4TypeAllow, 0, 0, 0x7, owner}},
		},
		"a named group with read only": {
			entries: [][5]uint32{{nfs4TypeAllow, nfs4FlagIdentifierGroup, 0, 0x1, 77}},
			want:    PrincipalNamedGroup,
		},
		"a named user with only the trivial bits": {
			entries: [][5]uint32{{nfs4TypeAllow, 0, 0, nfs4TrivialMask, 4242}},
		},
		"a deny entry": {
			entries: [][5]uint32{{nfs4TypeDeny, 0, 0, 0x7, 4242}},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ps, err := parseNFS4ACL(buildNFS4List(tc.entries...), &syscall.Stat_t{Gid: 9}, wantReach)
			if err != nil {
				t.Fatalf("parseNFS4ACL: %v", err)
			}
			if got := reachClasses(ps, owner); got != tc.want {
				t.Errorf("reach = %v, want %v (principals %v)", got, tc.want, ps)
			}
		})
	}
}

func TestParseNFS4ACLReachOnRealSamples(t *testing.T) {
	want := map[string]PrincipalClass{
		"dataset root, owned by a service account, mode 0770 with a named admin and a group grant": PrincipalNamedUser | PrincipalOwningGroup,
		"root-owned tools directory, mode 0750":                                                    PrincipalNamedUser | PrincipalOwningGroup,
		"root:service config directory, mode 0750":                                                 PrincipalNamedUser | PrincipalOwningGroup,
		zfs1777Sample: PrincipalOwningGroup | PrincipalEveryone,
	}
	for name, tc := range nfs4Samples {
		t.Run(name, func(t *testing.T) {
			blob, err := base64.StdEncoding.DecodeString(tc.b64)
			if err != nil {
				t.Fatalf("decoding the fixture: %v", err)
			}
			ps, err := parseNFS4ACL(blob, &syscall.Stat_t{Uid: tc.uid, Gid: tc.gid}, wantReach)
			if err != nil {
				t.Fatalf("parseNFS4ACL: %v", err)
			}
			if got := reachClasses(ps, int(tc.uid)); got != want[name] {
				t.Errorf("reach = %v, want %v", got, want[name])
			}
		})
	}
}

// TestParsePOSIXACLReachCountsAnyPermission pins that reach reads r, w and x,
// under the mask, with other:: unmasked.
func TestParsePOSIXACLReachCountsAnyPermission(t *testing.T) {
	const rwx, r = 7, 4
	tests := map[string]struct {
		entries []posixACLEntry
		want    PrincipalClass
	}{
		"a named user with read": {
			entries: []posixACLEntry{
				{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
				{tag: posixTagUser, perm: r, id: 1234},
				{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
				{tag: posixTagMask, perm: r, id: aclUndefinedID},
				{tag: posixTagOther, perm: 0, id: aclUndefinedID},
			},
			want: PrincipalNamedUser,
		},
		"a mask of nothing caps every named entry and the owning group": {
			entries: []posixACLEntry{
				{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
				{tag: posixTagUser, perm: rwx, id: 1234},
				{tag: posixTagGroup, perm: rwx, id: 77},
				{tag: posixTagGroupObj, perm: rwx, id: aclUndefinedID},
				{tag: posixTagMask, perm: 0, id: aclUndefinedID},
				{tag: posixTagOther, perm: 0, id: aclUndefinedID},
			},
		},
		"other with read under a mask of nothing": {
			entries: []posixACLEntry{
				{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
				{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
				{tag: posixTagMask, perm: 0, id: aclUndefinedID},
				{tag: posixTagOther, perm: r, id: aclUndefinedID},
			},
			want: PrincipalEveryone,
		},
		"the owning group and a named group with read": {
			entries: []posixACLEntry{
				{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
				{tag: posixTagGroup, perm: r, id: 77},
				{tag: posixTagGroupObj, perm: r, id: aclUndefinedID},
				{tag: posixTagMask, perm: rwx, id: aclUndefinedID},
				{tag: posixTagOther, perm: 0, id: aclUndefinedID},
			},
			want: PrincipalNamedGroup | PrincipalOwningGroup,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ps, err := parsePOSIXACL(encodePOSIXACL(tc.entries), &syscall.Stat_t{Gid: 8888}, wantReach)
			if err != nil {
				t.Fatalf("parsePOSIXACL: %v", err)
			}
			if got := reachClasses(ps, 1000); got != tc.want {
				t.Errorf("reach = %v, want %v (principals %v)", got, tc.want, ps)
			}
		})
	}
}

func openReachTarget(t *testing.T) (*os.File, os.FileInfo) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "target"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	fi, err := f.Stat()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	return f, fi
}

func TestFileACLReachReadsTheDescriptor(t *testing.T) {
	f, fi := openReachTarget(t)
	tests := map[string]struct {
		attr    string
		blob    []byte
		want    PrincipalClass
		wantErr bool
	}{
		"no list": {attr: "system.nothing.served"},
		"an NFSv4 named user with read and write": {
			attr: xattrNFS4XDR,
			blob: buildNFS4List(zfsOwnerFull, [5]uint32{nfs4TypeAllow, 0, 0, 0x3, 4242}, zfsGroupTrivial, zfsEveryoneTrivial),
			want: PrincipalNamedUser,
		},
		"the trivial NFSv4 list": {
			attr: xattrNFS4XDR,
			blob: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial),
		},
		"a string-principal list": {attr: xattrNFS4ACL, blob: []byte("string principals"), wantErr: true},
		"an undecodable XDR list": {attr: xattrNFS4XDR, blob: []byte("not an acl"), wantErr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			old := fgetxattrFn
			fgetxattrFn = serveFile(tc.attr, tc.blob)
			defer func() { fgetxattrFn = old }()

			r, err := fileACLReach(f, fi, os.Geteuid())
			got, decoded := r.own, r.decoded
			if tc.wantErr {
				if !errors.Is(err, errACLUnreadable) {
					t.Errorf("fileACLReach = %v, %v; want errACLUnreadable", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("fileACLReach = %v, %v; want %v, nil", got, err, tc.want)
			}
			if wantDecoded := tc.attr != "system.nothing.served"; decoded != wantDecoded {
				t.Errorf("fileACLReach decoded = %t, want %t", decoded, wantDecoded)
			}
		})
	}
}

func TestFileACLReachRefusesAReadError(t *testing.T) {
	f, fi := openReachTarget(t)
	old := fgetxattrFn
	fgetxattrFn = func(int, string, []byte) (int, error) { return 0, syscall.EIO }
	defer func() { fgetxattrFn = old }()

	_, err := fileACLReach(f, fi, os.Geteuid())
	if !errors.Is(err, errACLUnreadable) || !errors.Is(err, syscall.EIO) {
		t.Errorf("fileACLReach error = %v, want errACLUnreadable wrapping EIO", err)
	}
}

func TestFileACLReachRefusesAClosedFile(t *testing.T) {
	f, fi := openReachTarget(t)
	_ = f.Close()
	if _, err := fileACLReach(f, fi, os.Geteuid()); !errors.Is(err, errACLUnreadable) {
		t.Errorf("fileACLReach on a closed file = %v, want errACLUnreadable", err)
	}
}

// TestFgetxattrReadsTheKernelAttribute checks the raw syscall against
// syscall.Getxattr on the same object.
func TestFgetxattrReadsTheKernelAttribute(t *testing.T) {
	f, _ := openReachTarget(t)
	const attr = "user.filesafe_probe"
	value := []byte("0123456789")
	if err := syscall.Setxattr(f.Name(), attr, value, 0); err != nil {
		t.Skipf("this filesystem does not accept a user extended attribute: %v", err)
	}
	conn, err := f.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn: %v", err)
	}
	buf := make([]byte, 64)
	var (
		n       int
		readErr error
	)
	if err := conn.Control(func(fd uintptr) { n, readErr = fgetxattr(int(fd), attr, buf) }); err != nil {
		t.Fatalf("Control: %v", err)
	}
	if readErr != nil || string(buf[:n]) != string(value) {
		t.Errorf("fgetxattr = %q, %v; want %q", buf[:n], readErr, value)
	}
	if err := conn.Control(func(fd uintptr) { _, readErr = fgetxattr(int(fd), "user.absent", buf) }); err != nil {
		t.Fatalf("Control: %v", err)
	}
	if !errors.Is(readErr, syscall.ENODATA) {
		t.Errorf("fgetxattr of an absent attribute = %v, want ENODATA", readErr)
	}
}

// TestFileACLReachOnTheRealFilesystem reads a new private file's own list: none
// on ext4 and tmpfs, the trivial one on OpenZFS, and neither grants reach. On a
// filesystem serving system.nfs4_acl_xdr it also writes a named-user grant and
// reads it back.
func TestFileACLReachOnTheRealFilesystem(t *testing.T) {
	f, fi := openReachTarget(t)
	euid := os.Geteuid()
	r, err := fileACLReach(f, fi, os.Geteuid())
	if got := r.own; err != nil || got != 0 {
		t.Fatalf("fileACLReach on a new 0600 file = %v, %v; want none", got, err)
	}
	if _, err := syscall.Getxattr(f.Name(), xattrNFS4XDR, make([]byte, 1024)); err != nil {
		t.Skipf("this filesystem serves no %s: %v", xattrNFS4XDR, err)
	}
	stranger := uint32(euid + 1000)
	list := buildNFS4List(zfsOwnerFull, [5]uint32{nfs4TypeAllow, 0, 0, 0x3, stranger}, zfsGroupTrivial, zfsEveryoneTrivial)
	if err := syscall.Setxattr(f.Name(), xattrNFS4XDR, list, 0); err != nil {
		t.Skipf("this filesystem refused an NFSv4 list: %v", err)
	}
	r, err = fileACLReach(f, fi, os.Geteuid())
	if got := r.own; err != nil || got != PrincipalNamedUser {
		t.Errorf("fileACLReach after granting uid %d rw = %v, %v; want %v", stranger, got, err, PrincipalNamedUser)
	}
}
