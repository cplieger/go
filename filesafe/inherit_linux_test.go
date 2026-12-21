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
				wantCustody(t, err, tc.kind, root)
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
	t.Run("a path that ends back on a directory it passed judges it as the root", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "tools")
		mkdirExact(t, root, 0o750)
		mkdirExact(t, filepath.Join(root, "sub"), 0o750)
		if err := os.Symlink(".", filepath.Join(root, "here")); err != nil {
			t.Fatal(err)
		}
		servePathLists(t, root, nfs4([5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID}), nil)
		for _, dir := range []string{root + "/sub/..", root + "/here", root + "/here/"} {
			ce := wantCustody(t, (Trust{}).CheckCustody(dir, true), CustodyInheritedWriter, root)
			wantPrincipal(t, ce, PrincipalNamedUser, int64(strangerUID))
		}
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

// Under leafIsRoot the root is judged once, as the root, from one read of its
// list: a sticky root has no exemption, so a stranger who may rewrite its list
// is a writer of it, not a sticky ancestor's controller.
func TestCheckCustody_JudgesTheRootOnce(t *testing.T) {
	stranger := [5]uint32{nfs4TypeAllow, 0, 0, nfs4WriteACL, strangerUID}
	for name, tc := range map[string]struct {
		mode   os.FileMode
		grant  bool
		refuse CustodyKind
	}{
		"a plain root":                         {mode: 0o750},
		"a sticky root":                        {mode: os.ModeSticky | 0o750},
		"a sticky root a stranger may rewrite": {mode: os.ModeSticky | 0o750, grant: true, refuse: CustodyWriter},
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "tools")
			mkdirExact(t, root, 0o750)
			if err := os.Chmod(root, tc.mode); err != nil {
				t.Fatal(err)
			}
			entries := [][5]uint32{zfsOwnerFull}
			if tc.grant {
				entries = append(entries, stranger)
			}
			entries = append(entries, zfsGroupTrivial, zfsEveryoneTrivial)
			servePathLists(t, root, map[string][]byte{xattrNFS4XDR: buildNFS4List(entries...)}, nil)
			resolved, served := mustEval(t, root), getxattrFn
			reads := 0
			getxattrFn = func(path, attr string, dest []byte) (int, error) {
				if path == resolved && attr == xattrNFS4XDR {
					reads++
				}
				return served(path, attr, dest)
			}
			err := (Trust{}).CheckCustody(root, true)
			if tc.refuse == 0 && err != nil {
				t.Fatalf("CheckCustody(root, true) = %v, want nil", err)
			}
			if tc.refuse != 0 {
				ce := wantCustody(t, err, tc.refuse, root)
				wantPrincipal(t, ce, PrincipalNamedUser, int64(strangerUID))
			}
			if reads != 1 {
				t.Errorf("the root's list was read %d times, want once", reads)
			}
		})
	}
	t.Run("the filesystem root", func(t *testing.T) {
		top := filepath.Join(t.TempDir(), "top")
		if err := os.Symlink("/", top); err != nil {
			t.Fatal(err)
		}
		servePathLists(t, "/", map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull,
			[5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagInheritOnly, 0, nfs4WriteData, strangerUID},
			zfsGroupTrivial, zfsEveryoneTrivial)}, nil)
		served := getxattrFn
		// A walk through a link to / judges / once on the way and once at its end.
		for dir, want := range map[string]int{"/": 1, top: 2} {
			reads := 0
			getxattrFn = func(path, attr string, dest []byte) (int, error) {
				if path == "/" && attr == xattrNFS4XDR {
					reads++
				}
				return served(path, attr, dest)
			}
			ce := wantCustody(t, (Trust{}).CheckCustody(dir, true), CustodyInheritedWriter, "/")
			wantPrincipal(t, ce, PrincipalNamedUser, int64(strangerUID))
			if reads != want {
				t.Errorf("CheckCustody(%q): the list of / was read %d times, want %d", dir, reads, want)
			}
		}
	})
}

// The folder a path ends on is judged once, after the walk, and a sticky
// folder's sharing is read only where a link in it is checked: each row counts
// the reads of the sticky folder's list.
func TestCheckCustody_ReadsAStickyListOnlyForAQuestion(t *testing.T) {
	for name, tc := range map[string]struct {
		sub        string // appended to the sticky folder's path
		leafIsRoot bool
		reads      int
	}{
		"the sticky folder":                      {reads: 1},
		"the sticky folder as the root":          {leafIsRoot: true, reads: 1},
		"a return to it through ..":              {sub: "/sub/..", reads: 2},
		"a return to it through .., as the root": {sub: "/sub/..", leafIsRoot: true, reads: 2},
	} {
		t.Run(name, func(t *testing.T) {
			shared := filepath.Join(t.TempDir(), "shared")
			mkdirExact(t, shared, 0o750)
			mkdirExact(t, filepath.Join(shared, "sub"), 0o750)
			if err := os.Chmod(shared, os.ModeSticky|0o750); err != nil {
				t.Fatal(err)
			}
			servePathLists(t, shared, map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)}, nil)
			resolved, served := mustEval(t, shared), getxattrFn
			reads := 0
			getxattrFn = func(path, attr string, dest []byte) (int, error) {
				if path == resolved && attr == xattrNFS4XDR {
					reads++
				}
				return served(path, attr, dest)
			}
			if err := (Trust{}).CheckCustody(shared+tc.sub, tc.leafIsRoot); err != nil {
				t.Fatalf("CheckCustody(shared%s, %t) = %v, want nil", tc.sub, tc.leafIsRoot, err)
			}
			if reads != tc.reads {
				t.Errorf("the sticky folder's list was read %d times, want %d", reads, tc.reads)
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
		owner DirOwner
		root  bool // a chown to another uid needs root
	}{
		"EnsurePrivateDirInRoot WithOwner the effective ids, after the chown": {owner: DirOwner{UID: os.Geteuid(), GID: os.Getegid()}},
		"EnsurePrivateDirInRoot WithOwner another uid, after the chown":       {owner: DirOwner{UID: int(strangerUID), GID: int(strangerUID)}, root: true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.root && os.Geteuid() != 0 {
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
