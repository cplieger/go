package filesafe

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// nfs4NoPropagate is NO_PROPAGATE_INHERIT (RFC 7530 section 6.2.1.4.1): it
// stops an entry going past the immediate child, not its grant to that child.
const nfs4NoPropagate uint32 = 0x0004

// A directory's inheritable entries are reported in their own fields, apart
// from the directory's own access, for the immediate children only.
func TestDirReach_ReportsInheritableGrants(t *testing.T) {
	stranger := strangerUID
	self := uint32(os.Geteuid())
	nfs4 := func(entries ...[5]uint32) map[string][]byte {
		all := append([][5]uint32{zfsOwnerFull}, entries...)
		all = append(all, zfsGroupTrivial, zfsEveryoneTrivial)
		return map[string][]byte{xattrNFS4XDR: buildNFS4List(all...)}
	}
	def := func(entries ...posixACLEntry) map[string][]byte {
		return map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(entries)}
	}
	userObj := posixACLEntry{tag: posixTagUserObj, perm: 7, id: aclUndefinedID}
	groupNone := posixACLEntry{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID}
	otherNone := posixACLEntry{tag: posixTagOther, perm: 0, id: aclUndefinedID}
	mask := func(perm uint16) posixACLEntry {
		return posixACLEntry{tag: posixTagMask, perm: perm, id: aclUndefinedID}
	}
	tests := map[string]struct {
		lists map[string][]byte
		mode  os.FileMode
		want  *Reach
	}{
		"a file-only inherit-only read": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, 0x1, stranger}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser},
		},
		"a directory-only inherit-only write": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, 0, 0x6, stranger}),
			want:  &Reach{Kind: ReachDir, DirInheritance: PrincipalNamedUser},
		},
		"an entry that applies to the directory and to both children": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit, 0, 0x3, stranger}),
			want:  &Reach{Kind: ReachDir, Principals: PrincipalNamedUser, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"no-propagate still reaches the immediate child": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly | nfs4NoPropagate, 0, 0x1, stranger}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"an inheritable named group": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly | nfs4FlagIdentifierGroup, 0, 0x1, 4343}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedGroup},
		},
		"an inheritable group@ is the owning group": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly | nfs4FlagIdentifierGroup, nfs4WhoIsSpecial, 0x001200ef, nfs4WhoGroup}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalOwningGroup, DirInheritance: PrincipalOwningGroup},
		},
		"an inheritable everyone@": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, nfs4WhoIsSpecial, nfs4TrivialMask | 0x1, nfs4WhoEveryone}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalEveryone},
		},
		"an inheritable trivial grant is no access": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, nfs4WhoIsSpecial, nfs4TrivialMask, nfs4WhoEveryone}),
		},
		"an inheritable owner@ is the owner's": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, nfs4WhoIsSpecial, 0x001f01ff, nfs4WhoOwner}),
		},
		"an inheritable named user that is the directory's owner": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, 0x3, self}),
		},
		"an earlier DENY still counts the ALLOW": {
			lists: nfs4(
				[5]uint32{nfs4TypeDeny, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, 0x1, stranger},
				[5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, 0x1, stranger},
			),
			want: &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser},
		},
		"a default named user within the default mask": {
			lists: def(userObj, posixACLEntry{tag: posixTagUser, perm: 6, id: stranger}, groupNone, mask(6), otherNone),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"a default group:: within the default mask": {
			lists: def(userObj, posixACLEntry{tag: posixTagGroupObj, perm: 4, id: aclUndefinedID}, mask(4), otherNone),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalOwningGroup, DirInheritance: PrincipalOwningGroup},
		},
		"a default named user the default mask hides": {
			lists: def(userObj, posixACLEntry{tag: posixTagUser, perm: 7, id: stranger}, groupNone, mask(0), otherNone),
		},
		"a default named group within the default mask": {
			lists: def(userObj, groupNone, posixACLEntry{tag: posixTagGroup, perm: 4, id: 4343}, mask(4), otherNone),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedGroup, DirInheritance: PrincipalNamedGroup},
		},
		"a default named group the default mask hides": {
			lists: def(userObj, groupNone, posixACLEntry{tag: posixTagGroup, perm: 6, id: 4343}, mask(1), otherNone),
		},
		"a default other:: is not masked": {
			lists: def(userObj, groupNone, mask(0), posixACLEntry{tag: posixTagOther, perm: 4, id: aclUndefinedID}),
			want:  &Reach{Kind: ReachDir, FileInheritance: PrincipalEveryone, DirInheritance: PrincipalEveryone},
		},
		"a default mask alone grants nothing": {
			lists: def(userObj, groupNone, mask(7), otherNone),
		},
		"a default user:: entry is the owner's": {
			lists: def(userObj, groupNone, otherNone),
		},
		"a default list beside the mode of a directory with no access list": {
			lists: def(userObj, posixACLEntry{tag: posixTagUser, perm: 4, id: stranger}, groupNone, mask(4), otherNone),
			mode:  0o750,
			want:  &Reach{Kind: ReachDir, Principals: PrincipalGroupBits, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			mode := tc.mode
			if mode == 0 {
				mode = 0o700
			}
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, mode)
			fakeXattrs(t, serveMany(tc.lists))
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			assertInherit(t, got, tc.want)
		})
	}
	t.Run("a file reports no inheritance", func(t *testing.T) {
		f, _ := openFileAt(t, 0o600)
		fakeXattrs(t, serveMany(nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit, 0, 0x1, stranger})))
		got, err := CheckDataFile(f)
		if err != nil {
			t.Fatalf("CheckDataFile = %v, want nil", err)
		}
		assertInherit(t, got, &Reach{Kind: ReachFile, Principals: PrincipalNamedUser})
	})
}

// assertInherit compares a reach field by field, the inheritance fields
// included, nil meaning the owner alone.
func assertInherit(t *testing.T, got, want *Reach) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("reach = %+v, want nil (nothing beyond the owner)", *got)
	case want != nil && got == nil:
		t.Errorf("reach = nil, want %+v", *want)
	case want != nil && *got != *want:
		t.Errorf("reach = %+v, want %+v", *got, *want)
	}
}

// A list that cannot be read or decoded makes the reach unproven, and what was
// observed survives: the mode's classes, and a POSIX.1e list read on its own.
// An OpenZFS list that fails to decode carries its own inheritable entries, so
// no default list is read beside it.
func TestDirReach_AListThatCannotBeReadIsUnproven(t *testing.T) {
	list := func(user uint16) []byte {
		return encodePOSIXACL([]posixACLEntry{
			{tag: posixTagUserObj, perm: 7, id: aclUndefinedID},
			{tag: posixTagUser, perm: user, id: strangerUID},
			{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
			{tag: posixTagMask, perm: 7, id: aclUndefinedID},
			{tag: posixTagOther, perm: 0, id: aclUndefinedID},
		})
	}
	malformed := []byte{2, 0, 0, 0, 1}
	tests := map[string]struct {
		lists map[string][]byte
		errs  map[string]error
		want  Reach
	}{
		"an unreadable default list beside a decoded access list": {
			lists: map[string][]byte{xattrPOSIXACL: list(5)},
			errs:  map[string]error{xattrPOSIXDefaultACL: syscall.EIO},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalNamedUser},
		},
		"a malformed default list beside a decoded access list": {
			lists: map[string][]byte{xattrPOSIXACL: list(5), xattrPOSIXDefaultACL: malformed},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalNamedUser},
		},
		"an unreadable access list beside a decoded default list": {
			lists: map[string][]byte{xattrPOSIXDefaultACL: list(4)},
			errs:  map[string]error{xattrPOSIXACL: syscall.EIO},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"a malformed access list beside a decoded default list": {
			lists: map[string][]byte{xattrPOSIXACL: malformed, xattrPOSIXDefaultACL: list(4)},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"an unreadable OpenZFS list beside a decoded default list": {
			lists: map[string][]byte{xattrPOSIXDefaultACL: list(4)},
			errs:  map[string]error{xattrNFS4XDR: syscall.EIO},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"an NFS client list beside a decoded default list": {
			lists: map[string][]byte{xattrNFS4ACL: {0, 0, 0, 0}, xattrPOSIXDefaultACL: list(4)},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser},
		},
		"a malformed OpenZFS list beside a default list": {
			lists: map[string][]byte{xattrNFS4XDR: malformed, xattrPOSIXDefaultACL: list(4)},
			want:  Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, 0o750)
			fakeXattrs(t, func(fd int, attr string, dest []byte) (int, error) {
				if err, ok := tc.errs[attr]; ok {
					return 0, err
				}
				return serveMany(tc.lists)(fd, attr, dest)
			})
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			assertInherit(t, got, &tc.want)
		})
	}
}

// Every directory form reports inheritable grants, the private ones in their
// result and their warning; none refuses for them.
func TestDirReach_ShowsInEveryDirectoryForm(t *testing.T) {
	lists := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull,
		[5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, 0x1, strangerUID},
		zfsGroupTrivial, zfsEveryoneTrivial)}
	want := &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser}
	setup := func(t *testing.T) (string, *os.Root) {
		t.Helper()
		base := t.TempDir()
		mkdirExact(t, filepath.Join(base, "data"), 0o700)
		root, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		fakeXattrs(t, serveMany(lists))
		return filepath.Join(base, "data"), root
	}
	forms := map[string]func(dir string, root *os.Root) (*Reach, error){
		"CheckDataDir":        func(dir string, _ *os.Root) (*Reach, error) { return CheckDataDir(dir) },
		"EnsureDataDir":       func(dir string, _ *os.Root) (*Reach, error) { return EnsureDataDir(dir) },
		"CheckDataDirInRoot":  func(_ string, root *os.Root) (*Reach, error) { return CheckDataDirInRoot(root, "data") },
		"EnsureDataDirInRoot": func(_ string, root *os.Root) (*Reach, error) { return EnsureDataDirInRoot(root, "data") },
		"ReachOf": func(dir string, _ *os.Root) (*Reach, error) {
			d, err := os.Open(dir)
			if err != nil {
				return nil, err
			}
			defer func() { _ = d.Close() }()
			return ReachOf(d)
		},
		"EnsurePrivateDir": func(dir string, _ *os.Root) (*Reach, error) {
			res, err := EnsurePrivateDir(dir)
			return res.Reach, err
		},
		"EnsurePrivateDirInRoot": func(_ string, root *os.Root) (*Reach, error) {
			res, err := EnsurePrivateDirInRoot(root, "data")
			return res.Reach, err
		},
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			dir, root := setup(t)
			got, err := form(dir, root)
			if err != nil {
				t.Fatalf("%s = %v, want nil: a reach never refuses", name, err)
			}
			assertInherit(t, got, want)
		})
	}
	for name, check := range map[string]func(dir string, root *os.Root) error{
		"CheckPrivateDir":       func(dir string, _ *os.Root) error { return CheckPrivateDir(dir) },
		"CheckPrivateDirInRoot": func(_ string, root *os.Root) error { return CheckPrivateDirInRoot(root, "data") },
	} {
		t.Run(name+" warns", func(t *testing.T) {
			dir, root := setup(t)
			var buf bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			if err := check(dir, root); err != nil {
				t.Fatalf("%s = %v, want nil", name, err)
			}
			if !strings.Contains(buf.String(), "new files reachable by named user") {
				t.Errorf("%s logged %q, want a warning naming the new files' reach", name, buf.String())
			}
		})
	}
}

// The warning names each part of a reach that is set.
func TestReachString_NamesTheInheritance(t *testing.T) {
	tests := map[string]struct {
		reach Reach
		want  string
	}{
		"own and file inheritance": {
			reach: Reach{Kind: ReachDir, Principals: PrincipalOwningGroup, FileInheritance: PrincipalNamedUser},
			want:  "directory reachable by owning group; new files reachable by named user",
		},
		"file inheritance only": {
			reach: Reach{Kind: ReachDir, FileInheritance: PrincipalEveryone},
			want:  "new files reachable by everyone",
		},
		"directory inheritance only": {
			reach: Reach{Kind: ReachDir, DirInheritance: PrincipalNamedGroup},
			want:  "new directories reachable by named group",
		},
		"all three": {
			reach: Reach{Kind: ReachDir, Principals: PrincipalNamedUser, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalEveryone},
			want:  "directory reachable by named user; new files reachable by named user; new directories reachable by everyone",
		},
		"unproven, as today": {
			reach: Reach{Kind: ReachUnproven, Principals: PrincipalGroupBits},
			want:  "reach unproven; observed group bits",
		},
		"unproven with an observed inheritance": {
			reach: Reach{Kind: ReachUnproven, FileInheritance: PrincipalNamedUser},
			want:  "reach unproven; new files reachable by named user",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.reach.String(); got != tc.want {
				t.Errorf("String() = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("JSON carries both fields", func(t *testing.T) {
		want := Reach{Kind: ReachDir, Principals: PrincipalOwningGroup, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalEveryone}
		b, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"FileInheritance":1`, `"DirInheritance":8`} {
			if !strings.Contains(string(b), field) {
				t.Errorf("json = %s, want it to carry %s", b, field)
			}
		}
		var got Reach
		if err := json.Unmarshal(b, &got); err != nil || got != want {
			t.Errorf("json.Unmarshal(%s) = %+v, %v; want %+v", b, got, err, want)
		}
	})
}

// servePathLists answers getxattr on target, resolved, from lists, a read of
// an attribute in errs with its error, and ENODATA for every other path or
// attribute.
func servePathLists(t *testing.T, target string, lists map[string][]byte, errs map[string]error) {
	t.Helper()
	resolved := mustEval(t, target)
	old := getxattrFn
	t.Cleanup(func() { getxattrFn = old })
	getxattrFn = func(path, name string, dest []byte) (int, error) {
		if path != resolved {
			return 0, syscall.ENODATA
		}
		if err, ok := errs[name]; ok {
			return 0, err
		}
		blob, ok := lists[name]
		if !ok {
			return 0, syscall.ENODATA
		}
		return serveOne(name, blob)(path, name, dest)
	}
}

// CheckCustody(dir, true) refuses an inheritable entry that hands another
// principal write or control on what is created in dir; nothing else judges
// inheritance.
func TestCheckCustody_JudgesTheRootsInheritableEntries(t *testing.T) {
	sample := nfs4Samples["root:service config directory, mode 0750"]
	zfsSample, err := base64.StdEncoding.DecodeString(sample.b64)
	if err != nil {
		t.Fatal(err)
	}
	nfs4 := func(entries ...[5]uint32) map[string][]byte {
		all := append([][5]uint32{zfsOwnerFull}, entries...)
		all = append(all, zfsGroupTrivial, zfsEveryoneTrivial)
		return map[string][]byte{xattrNFS4XDR: buildNFS4List(all...)}
	}
	def := func(entries ...posixACLEntry) map[string][]byte {
		return map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(entries)}
	}
	userObj := posixACLEntry{tag: posixTagUserObj, perm: 7, id: aclUndefinedID}
	groupNone := posixACLEntry{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID}
	otherNone := posixACLEntry{tag: posixTagOther, perm: 0, id: aclUndefinedID}
	mask := func(perm uint16) posixACLEntry {
		return posixACLEntry{tag: posixTagMask, perm: perm, id: aclUndefinedID}
	}
	type refusal struct {
		class PrincipalClass
		id    int64
	}
	tests := map[string]struct {
		lists map[string][]byte
		errs  map[string]error
		trust Trust
		want  *refusal
		kind  CustodyKind
	}{
		"the 0750 sample's inheritable group@ write": {
			lists: map[string][]byte{xattrNFS4XDR: zfsSample}, trust: Trust{UIDs: []int{3000}},
			want: &refusal{PrincipalOwningGroup, -1},
		},
		"an inheritable named writer": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"a subdirectory-only inheritable writer": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, 0, nfs4AppendData, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"an inheritable control grant": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteACL, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"an inheritable ownership grant": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteOwner, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"an inheritable delete grant": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4Delete, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"an inheritable delete-child grant": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, 0, nfs4DeleteChild, strangerUID}),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"an inheritable everyone@ writer": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoEveryone}),
			want:  &refusal{PrincipalEveryone, -1},
		},
		"a declared inheritable writer": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID}),
			trust: Trust{UIDs: []int{int(strangerUID)}},
		},
		"an inheritable read": {
			lists: nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, 0, 0x001200a9, strangerUID}),
		},
		"a default named writer within the default mask": {
			lists: def(userObj, posixACLEntry{tag: posixTagUser, perm: 6, id: strangerUID}, groupNone, mask(6), otherNone),
			want:  &refusal{PrincipalNamedUser, int64(strangerUID)},
		},
		"a default named writer the default mask hides": {
			lists: def(userObj, posixACLEntry{tag: posixTagUser, perm: 6, id: strangerUID}, groupNone, mask(4), otherNone),
		},
		"a default group:: writer": {
			lists: def(userObj, posixACLEntry{tag: posixTagGroupObj, perm: 6, id: aclUndefinedID}, mask(6), otherNone),
			want:  &refusal{PrincipalOwningGroup, -1},
		},
		"a default named group writer": {
			lists: def(userObj, groupNone, posixACLEntry{tag: posixTagGroup, perm: 2, id: 4343}, mask(2), otherNone),
			want:  &refusal{PrincipalNamedGroup, 4343},
		},
		"a default other:: writer the mask does not cap": {
			lists: def(userObj, groupNone, mask(0), posixACLEntry{tag: posixTagOther, perm: 2, id: aclUndefinedID}),
			want:  &refusal{PrincipalEveryone, -1},
		},
		"an unreadable default list": {
			errs: map[string]error{xattrPOSIXDefaultACL: syscall.EIO},
			kind: CustodyUnreadable,
		},
		"a malformed default list": {
			lists: map[string][]byte{xattrPOSIXDefaultACL: {2, 0, 0, 0, 1}},
			kind:  CustodyUnreadable,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "tools")
			mkdirExact(t, root, 0o750)
			servePathLists(t, root, tc.lists, tc.errs)
			err := tc.trust.CheckCustody(root, true)
			switch {
			case tc.kind != 0:
				wantPrincipal(t, wantCustody(t, err, tc.kind, root), 0, -1)
			case tc.want == nil && err != nil:
				t.Fatalf("CheckCustody(root, true) = %v, want nil", err)
			case tc.want != nil:
				ce := wantCustody(t, err, CustodyInheritedWriter, root)
				wantPrincipal(t, ce, tc.want.class, tc.want.id)
				if ce.Mode.Perm() != 0o750 {
					t.Errorf("Mode = %v, want the root's 0750", ce.Mode)
				}
				if !strings.Contains(err.Error(), "created in it") {
					t.Errorf("Error() = %q, want it to say the grant reaches what is created in the root", err)
				}
			}
		})
	}
	t.Run("only the root, and only under leafIsRoot", func(t *testing.T) {
		writer := nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID})
		parent := filepath.Join(t.TempDir(), "tools")
		leaf := filepath.Join(parent, "bin")
		mkdirExact(t, parent, 0o750)
		mkdirExact(t, leaf, 0o750)
		servePathLists(t, parent, writer, nil)
		if err := (Trust{}).CheckCustody(leaf, true); err != nil {
			t.Errorf("CheckCustody(leaf, true) with an inheritable writer on its parent = %v, want nil", err)
		}
		servePathLists(t, leaf, writer, nil)
		if err := (Trust{}).CheckCustody(leaf, false); err != nil {
			t.Errorf("CheckCustody(leaf, false) = %v, want nil: inheritance is judged for a creation root only", err)
		}
		if err := (Trust{}).CheckCustodyEntry(leaf); err != nil {
			t.Errorf("CheckCustodyEntry(leaf) = %v, want nil: an entry is judged as it exists", err)
		}
	})
	t.Run("a root reached through a link is judged where the link leads", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "real")
		mkdirExact(t, target, 0o750)
		link := filepath.Join(base, "tools")
		if err := os.Symlink("real", link); err != nil {
			t.Fatal(err)
		}
		servePathLists(t, target, nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID}), nil)
		ce := wantCustody(t, (Trust{}).CheckCustody(link, true), CustodyInheritedWriter, target)
		wantPrincipal(t, ce, PrincipalNamedUser, int64(strangerUID))
	})
	t.Run("the kind", func(t *testing.T) {
		if CustodyInheritedWriter != CustodyExamine+1 {
			t.Errorf("CustodyInheritedWriter = %d, want %d, after the existing kinds", CustodyInheritedWriter, CustodyExamine+1)
		}
		if got := CustodyInheritedWriter.String(); got != "inherited writer" {
			t.Errorf("String() = %q, want %q", got, "inherited writer")
		}
	})
}

// Each row walks one path under both values of leafIsRoot and counts each
// folder's list reads: one per check, as a folder passed, as the holder of a
// link followed, and as the destination. A missing read is a role left
// unjudged, an extra one a role judged twice or a sample no check needs. A
// refusal comes from the first visit that refuses, judged by its role.
func TestCheckCustody_JudgesEachVisitByItsRole(t *testing.T) {
	inheritOnly := [5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID}
	entryWrite := [5]uint32{nfs4TypeAllow, 0, 0, nfs4WriteData, strangerUID}
	control := [5]uint32{nfs4TypeAllow, 0, 0, nfs4WriteACL, strangerUID}
	type verdict struct {
		kind CustodyKind
		at   string // the refused folder or link
	}
	var none verdict
	inherited := func(at string) verdict { return verdict{CustodyInheritedWriter, at} }
	// Keys are folders under the fixture base, P/D/sub/leaf, or "/".
	for name, tc := range map[string]struct {
		path    string // under the base, unless absolute or cwd is set
		cwd     string
		sticky  []string
		grants  map[string][5]uint32 // one entry added to a folder's list
		fail    string               // its second list read fails
		foreign string               // a link reported as the stranger's
		reads   map[string]int
		want    [2]verdict // under false, then true
	}{
		"the filesystem root":                  {path: "/", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 1}, want: [2]verdict{none, inherited("/")}},
		"the filesystem root with two slashes": {path: "//", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 1}, want: [2]verdict{none, inherited("/")}},
		"the filesystem root with a dot":       {path: "/.", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 1}, want: [2]verdict{none, inherited("/")}},
		"a dot from the filesystem root":       {path: ".", cwd: "/", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 1}, want: [2]verdict{none, inherited("/")}},
		"the parent of the filesystem root":    {path: "/..", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 2}, want: [2]verdict{none, inherited("/")}},
		"a final link to the filesystem root":  {path: "P/D/top", grants: map[string][5]uint32{"/": inheritOnly}, reads: map[string]int{"/": 2}, want: [2]verdict{none, inherited("/")}},
		"a destination":                        {path: "P/D", reads: map[string]int{"P/D": 1}},
		"a sticky destination":                 {path: "P/D", sticky: []string{"P/D"}, reads: map[string]int{"P/D": 1}},
		"a sticky destination a stranger may write entries in": {
			path: "P/D", sticky: []string{"P/D"}, grants: map[string][5]uint32{"P/D": entryWrite},
			reads: map[string]int{"P/D": 1}, want: [2]verdict{none, {CustodyWriter, "P/D"}},
		},
		"a sticky destination a stranger may control": {
			path: "P/D", sticky: []string{"P/D"}, grants: map[string][5]uint32{"P/D": control},
			reads: map[string]int{"P/D": 1}, want: [2]verdict{{CustodyStickyControl, "P/D"}, {CustodyWriter, "P/D"}},
		},
		"a return through ..": {
			path: "P/D/sub/..", grants: map[string][5]uint32{"P/D": inheritOnly},
			reads: map[string]int{"P/D": 2}, want: [2]verdict{none, inherited("P/D")},
		},
		"a return through .. to a sticky folder": {path: "P/D/sub/..", sticky: []string{"P/D"}, reads: map[string]int{"P/D": 2}},
		"a return to a sticky folder a stranger may control": {
			path: "P/D/sub/..", sticky: []string{"P/D"}, grants: map[string][5]uint32{"P/D": control},
			reads: map[string]int{"P/D": 1}, want: [2]verdict{{CustodyStickyControl, "P/D"}, {CustodyStickyControl, "P/D"}},
		},
		"a return whose second read fails": {
			path: "P/D/sub/..", fail: "P/D",
			reads: map[string]int{"P/D": 2}, want: [2]verdict{{CustodyUnreadable, "P/D"}, {CustodyUnreadable, "P/D"}},
		},
		"a sticky folder passed and named again": {
			path: "P/D/../D", sticky: []string{"P", "P/D"}, grants: map[string][5]uint32{"P/D": inheritOnly},
			reads: map[string]int{"P": 1, "P/D": 2}, want: [2]verdict{none, inherited("P/D")},
		},
		"a final link to its own folder": {
			path: "P/D/here", grants: map[string][5]uint32{"P/D": inheritOnly},
			reads: map[string]int{"P/D": 2}, want: [2]verdict{none, inherited("P/D")},
		},
		"a final link to its own folder and a trailing slash": {
			path: "P/D/here/", grants: map[string][5]uint32{"P/D": inheritOnly},
			reads: map[string]int{"P/D": 2}, want: [2]verdict{none, inherited("P/D")},
		},
		"a final link through a sticky subfolder and back": {
			path: "P/D/up", sticky: []string{"P/D/sub"}, grants: map[string][5]uint32{"P/D": inheritOnly},
			reads: map[string]int{"P/D": 2, "P/D/sub": 1}, want: [2]verdict{none, inherited("P/D")},
		},
		"a middle link to a subfolder": {
			path: "P/D/link/leaf", grants: map[string][5]uint32{"P/D/sub/leaf": inheritOnly},
			reads: map[string]int{"P/D/sub": 1, "P/D/sub/leaf": 1}, want: [2]verdict{none, inherited("P/D/sub/leaf")},
		},
		"two links in one shared sticky folder": {
			path: "P/D/a", sticky: []string{"P/D"}, grants: map[string][5]uint32{"P/D": entryWrite},
			reads: map[string]int{"P/D": 3},
		},
		"a stranger's second link in one shared sticky folder": {
			path: "P/D/a", sticky: []string{"P/D"}, grants: map[string][5]uint32{"P/D": entryWrite}, foreign: "P/D/b",
			reads: map[string]int{"P/D": 3}, want: [2]verdict{{CustodyLinkOwner, "P/D/b"}, {CustodyLinkOwner, "P/D/b"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := mustEval(t, t.TempDir())
			abs := func(key string) string {
				if key == "/" {
					return key
				}
				return base + "/" + key
			}
			for _, dir := range []string{"P", "P/D", "P/D/sub", "P/D/sub/leaf"} {
				mode := os.FileMode(0o750)
				if slices.Contains(tc.sticky, dir) {
					mode |= os.ModeSticky
				}
				mkdirExact(t, abs(dir), mode)
			}
			for link, target := range map[string]string{"here": ".", "up": "sub/..", "link": "sub", "top": "/", "a": "b", "b": "sub"} {
				if err := os.Symlink(target, abs("P/D/"+link)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.foreign != "" {
				reportLinkOwner(t, abs(tc.foreign), strangerUID)
			}
			dir := tc.path
			if dir[0] != '/' && tc.cwd == "" {
				dir = base + "/" + dir // not Join, which cleans ".."
			}
			for i, leafIsRoot := range []bool{false, true} {
				t.Run(strconv.FormatBool(leafIsRoot), func(t *testing.T) {
					if tc.cwd != "" {
						t.Chdir(tc.cwd)
					}
					reads := map[string]int{}
					old := getxattrFn
					t.Cleanup(func() { getxattrFn = old })
					getxattrFn = func(path, attr string, dest []byte) (int, error) {
						if attr != xattrNFS4XDR {
							return 0, syscall.ENODATA
						}
						reads[path]++
						if tc.fail != "" && path == abs(tc.fail) && reads[path] == 2 {
							return 0, syscall.EIO
						}
						for key, grant := range tc.grants {
							if path == abs(key) {
								return serveOne(attr, buildNFS4List(zfsOwnerFull, grant, zfsGroupTrivial, zfsEveryoneTrivial))(path, attr, dest)
							}
						}
						return 0, syscall.ENODATA
					}
					err := (Trust{}).CheckCustody(dir, leafIsRoot)
					if want := tc.want[i]; want == none {
						if err != nil {
							t.Errorf("CheckCustody(%s, %t) = %v, want nil", tc.path, leafIsRoot, err)
						}
					} else {
						ce := wantCustody(t, err, want.kind, "")
						if d := depthOf(abs(want.at)); ce.Depth != d {
							t.Errorf("Depth = %d, want %d, the depth of %s", ce.Depth, d, want.at)
						}
						if want.kind == CustodyUnreadable {
							wantPrincipal(t, ce, 0, -1)
						} else {
							wantPrincipal(t, ce, PrincipalNamedUser, int64(strangerUID))
						}
					}
					for key, n := range tc.reads {
						if got := reads[abs(key)]; got != n {
							t.Errorf("CheckCustody(%s, %t) read the list of %s %d times, want %d", tc.path, leafIsRoot, key, got, n)
						}
					}
				})
			}
		})
	}
}

// An ensure that created a directory lists it again after its mode and owner
// are set: an entry put there before is ErrRaced, and the directory is left
// for a retry to find as existing.
func TestEnsure_RefusesAnEntryAddedBeforeTheTightening(t *testing.T) {
	plant := func(t *testing.T, dir string) {
		t.Helper()
		old := enforceMode
		t.Cleanup(func() { enforceMode = old })
		planted := false
		enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
			if !planted {
				planted = true
				if err := os.WriteFile(filepath.Join(dir, "planted"), nil, 0o600); err != nil {
					t.Errorf("planting: %v", err)
				}
			}
			return old(f, want, name)
		}
	}
	inRoot := func(base string, ensure func(*os.Root) error) error {
		root, err := os.OpenRoot(base)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		return ensure(root)
	}
	forms := map[string]struct {
		target func(base string) string
		run    func(ctx context.Context, base string) error
	}{
		"EnsureDataDir": {
			target: func(base string) string { return filepath.Join(base, "data") },
			run: func(_ context.Context, base string) error {
				_, err := EnsureDataDir(filepath.Join(base, "data"))
				return err
			},
		},
		"EnsurePrivateDir": {
			target: func(base string) string { return filepath.Join(base, "data") },
			run: func(_ context.Context, base string) error {
				_, err := EnsurePrivateDir(filepath.Join(base, "data"))
				return err
			},
		},
		"EnsureDataDirInRoot": {
			target: func(base string) string { return filepath.Join(base, "data") },
			run: func(_ context.Context, base string) error {
				return inRoot(base, func(root *os.Root) error {
					_, err := EnsureDataDirInRoot(root, "data")
					return err
				})
			},
		},
		"EnsurePrivateDirInRoot": {
			target: func(base string) string { return filepath.Join(base, "data") },
			run: func(_ context.Context, base string) error {
				return inRoot(base, func(root *os.Root) error {
					_, err := EnsurePrivateDirInRoot(root, "data")
					return err
				})
			},
		},
		"a WithMkdirMode level": {
			target: func(base string) string { return filepath.Join(base, "sub") },
			run: func(ctx context.Context, base string) error {
				_, err := WriteFile(ctx, filepath.Join(base, "sub", "f"), []byte("x"), WithMkdirMode(0o700))
				return err
			},
		},
		"the first of two WithMkdirMode levels": {
			target: func(base string) string { return filepath.Join(base, "a") },
			run: func(ctx context.Context, base string) error {
				_, err := WriteFile(ctx, filepath.Join(base, "a", "b", "f"), []byte("x"), WithMkdirMode(0o700))
				return err
			},
		},
		"a pending file under WithMkdirMode": {
			target: func(base string) string { return filepath.Join(base, "sub") },
			run: func(ctx context.Context, base string) error {
				p, err := NewPendingFile(ctx, filepath.Join(base, "sub", "f"), WithMkdirMode(0o700))
				if err != nil {
					return err
				}
				return p.Cleanup()
			},
		},
		"a probe under WithMkdirMode": {
			target: func(base string) string { return filepath.Join(base, "sub") },
			run: func(ctx context.Context, base string) error {
				res, err := ProbeWritable(ctx, filepath.Join(base, "sub"), WithMkdirMode(0o700))
				switch {
				case err != nil:
					return fmt.Errorf("ProbeWritable's own error %q, want any failure in the result", err.Error())
				case res.Err != nil && res.Phase != ProbePhaseMkdir:
					return fmt.Errorf("the probe failed at %v, want ProbePhaseMkdir: %q", res.Phase, res.Err.Error())
				case res.Err == nil && !res.OK():
					return fmt.Errorf("the probe has no error but stopped at %v", res.Phase)
				}
				return res.Err
			},
		},
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			withoutLists(t)
			base := t.TempDir()
			plant(t, form.target(base))
			if err := form.run(t.Context(), base); !errors.Is(err, ErrRaced) {
				t.Fatalf("%s = %v, want ErrRaced: an entry appeared before the tightening", name, err)
			}
			if _, err := os.Lstat(filepath.Join(form.target(base), "planted")); err != nil {
				t.Errorf("the planted entry: %v, want it left in place", err)
			}
			if _, err := os.Lstat(filepath.Join(base, "a", "b")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a level below the raced one: %v, want none made", err)
			}
			if err := form.run(t.Context(), base); err != nil {
				t.Errorf("a retry = %v, want nil: it finds the directory as existing", err)
			}
		})
	}
	for name, tc := range map[string]struct {
		owner    DirOwner
		rootOnly bool
	}{
		"EnsurePrivateDirInRoot WithOwner the effective ids, after the chown": {owner: DirOwner{UID: os.Geteuid(), GID: os.Getegid()}},
		"EnsurePrivateDirInRoot WithOwner another uid, after the chown":       {owner: DirOwner{UID: int(strangerUID), GID: int(strangerUID)}, rootOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.rootOnly && os.Geteuid() != 0 {
				t.Skip("a chown to another uid needs root")
			}
			withoutLists(t)
			base := t.TempDir()
			var chowned []int
			chown := chownDir
			t.Cleanup(func() { chownDir = chown })
			chownDir = func(f *os.File, uid, gid int) error {
				if err := chown(f, uid, gid); err != nil {
					return err
				}
				chowned = []int{uid, gid}
				if err := os.WriteFile(filepath.Join(base, "d", "planted"), nil, 0o600); err != nil {
					t.Errorf("planting: %v", err)
				}
				return nil
			}
			ensure := func() (PrivateDirResult, error) {
				root, err := os.OpenRoot(base)
				if err != nil {
					return PrivateDirResult{}, err
				}
				defer func() { _ = root.Close() }()
				return EnsurePrivateDirInRoot(root, "d", WithOwner(tc.owner))
			}
			if _, err := ensure(); !errors.Is(err, ErrRaced) {
				t.Fatalf("EnsurePrivateDirInRoot = %v, want ErrRaced: an entry was planted after the chown", err)
			}
			if !slices.Equal(chowned, []int{tc.owner.UID, tc.owner.GID}) {
				t.Errorf("the chown asked for %v, want [%d %d]", chowned, tc.owner.UID, tc.owner.GID)
			}
			chownDir = chown
			if res, err := ensure(); err != nil || res.Created {
				t.Errorf("a retry = %+v, %v; want the directory found as existing", res, err)
			}
			if _, err := os.Lstat(filepath.Join(base, "d", "planted")); err != nil {
				t.Errorf("the planted entry after the retry: %v, want it left in place", err)
			}
		})
	}
}
