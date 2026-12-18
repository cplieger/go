package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// serveMany answers each attribute in lists with its blob, in fgetxattrFn's
// shape, and ENODATA for every other.
func serveMany(lists map[string][]byte) func(int, string, []byte) (int, error) {
	return func(_ int, name string, dest []byte) (int, error) {
		blob, ok := lists[name]
		if !ok {
			return 0, syscall.ENODATA
		}
		return serveOne(name, blob)("", name, dest)
	}
}

// fakeXattrs replaces the descriptor reads with read and records every write
// and removal, which it does not apply.
func fakeXattrs(t *testing.T, read func(int, string, []byte) (int, error)) (sets map[string][]byte, removed *[]string) {
	t.Helper()
	oldGet, oldSet, oldRemove := fgetxattrFn, fsetxattrFn, fremovexattrFn
	t.Cleanup(func() { fgetxattrFn, fsetxattrFn, fremovexattrFn = oldGet, oldSet, oldRemove })
	sets = map[string][]byte{}
	removed = new([]string)
	fgetxattrFn = read
	fsetxattrFn = func(_ int, attr string, value []byte) error {
		sets[attr] = slices.Clone(value)
		return nil
	}
	fremovexattrFn = func(_ int, attr string) error {
		*removed = append(*removed, attr)
		return nil
	}
	return sets, removed
}

var (
	strangerRW         = [5]uint32{nfs4TypeAllow, 0, 0, 0x3, strangerUID}
	strangerGroupRead  = [5]uint32{nfs4TypeAllow, nfs4FlagIdentifierGroup, 0, 0x1, 4343}
	strangerInheritRWX = [5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, 0, 0x7, strangerUID}
	strangerInherited  = [5]uint32{nfs4TypeAllow, nfs4FlagInherited, 0, 0x7, strangerUID}
	everyoneRead       = [5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4TrivialMask | 0x1, nfs4WhoEveryone}
)

// posixMasked grants a named user rwx under a mask of ---, so it grants
// nothing.
var posixMasked = []posixACLEntry{
	{tag: posixTagUserObj, perm: 6, id: aclUndefinedID},
	{tag: posixTagUser, perm: 7, id: 4242},
	{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
	{tag: posixTagMask, perm: 0, id: aclUndefinedID},
	{tag: posixTagOther, perm: 0, id: aclUndefinedID},
}

func TestCheckPrivateFile_JudgesTheAccessControlList(t *testing.T) {
	tests := map[string]struct {
		lists map[string][]byte
		want  PrincipalClass
	}{
		"no list":                {},
		"the trivial NFSv4 list": {lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)}},
		"an NFSv4 named user with read and write": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerRW, zfsGroupTrivial, zfsEveryoneTrivial)},
			want:  PrincipalNamedUser,
		},
		"an NFSv4 named group and everyone with read": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerGroupRead, zfsGroupTrivial, everyoneRead)},
			want:  PrincipalNamedGroup | PrincipalEveryone,
		},
		"an NFSv4 inherit-only entry": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInheritRWX, zfsGroupTrivial, zfsEveryoneTrivial)},
		},
		"an NFSv4 named user equal to the effective uid": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, [5]uint32{nfs4TypeAllow, 0, 0, 0x7, uint32(os.Geteuid())}, zfsGroupTrivial, zfsEveryoneTrivial)},
		},
		"a POSIX.1e named user under a --- mask": {lists: map[string][]byte{xattrPOSIXACL: encodePOSIXACL(posixMasked)}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f, path := openFileAt(t, 0o600)
			fakeXattrs(t, serveMany(tc.lists))
			err := CheckPrivateFile(f)
			if tc.want == 0 {
				if err != nil {
					t.Errorf("CheckPrivateFile = %v, want nil", err)
				}
				return
			}
			mt, ok := errors.AsType[*ModeTooOpenError](err)
			if !ok || !errors.Is(err, ErrModeTooOpen) {
				t.Fatalf("CheckPrivateFile = %v, want a *ModeTooOpenError", err)
			}
			if mt.Principals != tc.want || mt.Mode != 0o600 {
				t.Errorf("ModeTooOpenError = {Mode: %#o, Principals: %v}, want {0600, %v}", uint32(mt.Mode), mt.Principals, tc.want)
			}
			if !strings.Contains(err.Error(), "remove the grant") || strings.Contains(err.Error(), path) {
				t.Errorf("Error() = %q, want the fix named and no path", err)
			}
		})
	}
}

// A key judge cannot show an unreadable or undecodable list owner-only, so it
// refuses as too open, holding only the errno.
func TestCheckPrivateFile_RefusesAListItCannotEvaluate(t *testing.T) {
	tests := map[string]struct {
		read  func(int, string, []byte) (int, error)
		cause error
	}{
		"a string-principal list": {read: serveMany(map[string][]byte{xattrNFS4ACL: []byte("string principals")}), cause: errACLDialectUnsupported},
		"an undecodable XDR list": {read: serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")}), cause: errACLUnreadable},
		"a read error": {
			read:  func(int, string, []byte) (int, error) { return 0, syscall.EIO },
			cause: syscall.EIO,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f, path := openFileAt(t, 0o600)
			fakeXattrs(t, tc.read)
			err := CheckPrivateFile(f)
			if !errors.Is(err, ErrModeTooOpen) || !errors.Is(err, tc.cause) {
				t.Fatalf("CheckPrivateFile = %v, want ErrModeTooOpen wrapping %v", err, tc.cause)
			}
			if _, ok := errors.AsType[*ModeTooOpenError](err); ok {
				t.Errorf("CheckPrivateFile = %#v, want no *ModeTooOpenError: no grant was read", err)
			}
			if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), xattrNFS4XDR) {
				t.Errorf("Error() = %q holds the path or the attribute", err)
			}
			if name, ok := FailedName(err); !ok || name != path {
				t.Errorf("FailedName() = (%q, %v), want (%q, true)", name, ok, path)
			}
		})
	}
}

func TestCheckPrivateDir_JudgesTheAccessControlList(t *testing.T) {
	named := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerRW, zfsGroupTrivial, zfsEveryoneTrivial)}
	inheritOnly := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInheritRWX, zfsGroupTrivial, zfsEveryoneTrivial)}
	checks := map[string]func(t *testing.T, dir string) error{
		"CheckPrivateDir": func(_ *testing.T, dir string) error { return CheckPrivateDir(dir) },
		"CheckPrivateDirInRoot": func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(filepath.Dir(dir))
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			return CheckPrivateDirInRoot(root, filepath.Base(dir))
		},
		"EnsurePrivateDir on a found directory": func(_ *testing.T, dir string) error {
			_, err := EnsurePrivateDir(dir)
			return err
		},
		"EnsurePrivateDir repairing a found directory's mode": func(t *testing.T, dir string) error {
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			_, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true))
			return err
		},
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keys")
			mkdirExact(t, dir, 0o700)

			fakeXattrs(t, serveMany(inheritOnly))
			if err := check(t, dir); err != nil {
				t.Errorf("an inherit-only grant: %v, want nil", err)
			}
			_ = os.Chmod(dir, 0o700)

			_, removed := fakeXattrs(t, serveMany(named))
			err := check(t, dir)
			mt, ok := errors.AsType[*ModeTooOpenError](err)
			if !ok || mt.Principals != PrincipalNamedUser || mt.Mode != 0o700 {
				t.Errorf("a named-user grant: %v, want a *ModeTooOpenError {Mode: 0700, Principals: named user}", err)
			}
			if len(*removed) != 0 {
				t.Errorf("removed %v from a found directory, want nothing removed", *removed)
			}
		})
	}
}

func TestDropInheritedACL(t *testing.T) {
	ownerMask := uint32(0x001e019f)
	tests := map[string]struct {
		lists       map[string][]byte
		dir         bool
		wantDropped bool
		wantSet     []byte
		wantRemoved []string
	}{
		"no list": {},
		"the trivial NFSv4 list": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)},
		},
		"an inherited NFSv4 named user": {
			lists:       map[string][]byte{xattrNFS4XDR: buildNFS4List(strangerInherited, [5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner}, zfsGroupTrivial, zfsEveryoneTrivial)},
			wantDropped: true,
			wantSet:     buildNFS4List([5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner}, zfsGroupTrivial, zfsEveryoneTrivial),
		},
		"an inherited owner@ beside an inherit-only one": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(
				[5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit | nfs4FlagInheritOnly, nfs4WhoIsSpecial, 0x7, nfs4WhoOwner},
				[5]uint32{nfs4TypeAllow, nfs4FlagInherited, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner},
				strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial,
			)},
			wantDropped: true,
			wantSet:     buildNFS4List([5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner}, zfsGroupTrivial, zfsEveryoneTrivial),
		},
		"an inheritable NFSv4 entry on a directory": {
			lists:       map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInheritRWX, zfsGroupTrivial, zfsEveryoneTrivial)},
			dir:         true,
			wantDropped: true,
			wantSet:     buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial),
		},
		"an NFSv4 DENY entry": {
			lists:       map[string][]byte{xattrNFS4XDR: buildNFS4List([5]uint32{nfs4TypeDeny, 0, nfs4WhoIsSpecial, 0x2, nfs4WhoEveryone}, zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)},
			wantDropped: true,
			wantSet:     buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial),
		},
		"a POSIX.1e access list": {
			lists:       map[string][]byte{xattrPOSIXACL: encodePOSIXACL(posixMasked)},
			wantDropped: true,
			wantRemoved: []string{xattrPOSIXACL},
		},
		"a POSIX.1e default list on a directory": {
			lists:       map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(posixMasked), xattrPOSIXACL: encodePOSIXACL(posixMasked)},
			dir:         true,
			wantDropped: true,
			wantRemoved: []string{xattrPOSIXDefaultACL, xattrPOSIXACL},
		},
		"a POSIX.1e default list on a file is not read": {
			lists: map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(posixMasked)},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f, _ := openFileAt(t, 0o600)
			sets, removed := fakeXattrs(t, serveMany(tc.lists))
			dropped, err := dropInheritedACL(f, tc.dir)
			if err != nil || dropped != tc.wantDropped {
				t.Fatalf("dropInheritedACL = %v, %v; want %v, nil", dropped, err, tc.wantDropped)
			}
			if got := sets[xattrNFS4XDR]; string(got) != string(tc.wantSet) {
				t.Errorf("wrote %x, want %x", got, tc.wantSet)
			}
			if !slices.Equal(*removed, tc.wantRemoved) {
				t.Errorf("removed %v, want %v", *removed, tc.wantRemoved)
			}
		})
	}
}

func TestDropInheritedACL_RefusesAListItCannotRewrite(t *testing.T) {
	tests := map[string]func(int, string, []byte) (int, error){
		"an undecodable XDR list": serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")}),
		"a string-principal list": serveMany(map[string][]byte{xattrNFS4ACL: []byte("string principals")}),
	}
	for name, read := range tests {
		t.Run(name, func(t *testing.T) {
			f, _ := openFileAt(t, 0o600)
			sets, _ := fakeXattrs(t, read)
			if _, err := dropInheritedACL(f, false); !errors.Is(err, errACLUnreadable) {
				t.Errorf("dropInheritedACL = %v, want errACLUnreadable", err)
			}
			if len(sets) != 0 {
				t.Errorf("wrote %v, want nothing written", sets)
			}
		})
	}
	t.Run("a failed write", func(t *testing.T) {
		f, _ := openFileAt(t, 0o600)
		fakeXattrs(t, serveMany(map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
		if _, err := dropInheritedACL(f, false); !errors.Is(err, syscall.EPERM) {
			t.Errorf("dropInheritedACL = %v, want EPERM", err)
		}
	})
}

// A created key folder or WithMode temp whose list cannot be rewritten fails
// the create rather than publishing key material others can reach.
func TestPrivateCreate_FailsWhenTheListCannotBeDropped(t *testing.T) {
	inherited := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}
	t.Run("EnsurePrivateDir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "keys")
		fakeXattrs(t, serveMany(inherited))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
		if _, err := EnsurePrivateDir(dir); !errors.Is(err, ErrModeTooOpen) || !errors.Is(err, syscall.EPERM) {
			t.Errorf("EnsurePrivateDir = %v, want ErrModeTooOpen wrapping EPERM", err)
		}
	})
	t.Run("WriteFile under WithMode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "key")
		fakeXattrs(t, serveMany(inherited))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
		_, err := WriteFile(t.Context(), path, []byte("k"), WithMode(0o600))
		we, ok := errors.AsType[*WriteError](err)
		if !ok || we.Phase != PhaseTempCreate || !errors.Is(err, ErrModeTooOpen) {
			t.Fatalf("WriteFile = %v, want a PhaseTempCreate WriteError matching ErrModeTooOpen", err)
		}
		if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 0 {
			t.Errorf("left %v behind, want the temp removed", entries)
		}
	})
	t.Run("WriteFile under WithMode, list still granting after the drop", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "key")
		fakeXattrs(t, serveMany(inherited))
		_, err := WriteFile(t.Context(), path, []byte("k"), WithMode(0o600))
		if mt, ok := errors.AsType[*ModeTooOpenError](err); !ok || mt.Principals != PrincipalNamedUser {
			t.Errorf("WriteFile = %v, want the judge's *ModeTooOpenError naming the named user", err)
		}
	})
}

// restrictedNFS4 stands in for OpenZFS with aclmode=restricted serving list:
// a drop's write replaces the list, and enforceMode fails with EPERM while
// the list holds more than a mode. It returns the list as it now stands.
func restrictedNFS4(t *testing.T, list []byte) func() []byte {
	t.Helper()
	fakeXattrs(t, func(fd int, name string, dest []byte) (int, error) {
		return serveMany(map[string][]byte{xattrNFS4XDR: list})(fd, name, dest)
	})
	fsetxattrFn = func(_ int, attr string, value []byte) error {
		if attr == xattrNFS4XDR {
			list = slices.Clone(value)
		}
		return nil
	}
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode) (os.FileMode, error) {
		if _, reset, err := nfs4TrivialList(list); err != nil || reset {
			return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
		}
		return orig(f, want)
	}
	return func() []byte { return list }
}

// A created key folder or WithMode temp drops what it inherited before its
// chmod, so a filesystem that refuses a chmod over an inherited list still
// ends it owner-only, owner@ keeping the access it inherited.
func TestPrivateCreate_DropsBeforeTheChmod(t *testing.T) {
	ownerMask := uint32(0x001e01ff)
	inherited := buildNFS4List(
		[5]uint32{nfs4TypeAllow, nfs4FlagInherited, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner},
		strangerInherited,
		[5]uint32{nfs4TypeAllow, nfs4FlagIdentifierGroup | nfs4FlagInherited, nfs4WhoIsSpecial, nfs4TrivialMask, nfs4WhoGroup},
		[5]uint32{nfs4TypeAllow, nfs4FlagInherited, nfs4WhoIsSpecial, nfs4TrivialMask, nfs4WhoEveryone},
	)
	want := buildNFS4List([5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, ownerMask, nfs4WhoOwner}, zfsGroupTrivial, zfsEveryoneTrivial)
	t.Run("EnsurePrivateDir", func(t *testing.T) {
		list := restrictedNFS4(t, inherited)
		res, err := EnsurePrivateDir(filepath.Join(t.TempDir(), "keys"))
		if err != nil || !res.Repaired || res.Mode != privateDirMode {
			t.Fatalf("EnsurePrivateDir = %+v, %v; want Repaired at 0700 and nil", res, err)
		}
		if got := list(); string(got) != string(want) {
			t.Errorf("list = %x, want %x", got, want)
		}
	})
	t.Run("WriteFile under WithMode", func(t *testing.T) {
		list := restrictedNFS4(t, inherited)
		path := filepath.Join(t.TempDir(), "key")
		if _, err := WriteFile(t.Context(), path, []byte("k"), WithMode(0o600)); err != nil {
			t.Fatalf("WriteFile = %v, want nil", err)
		}
		if got := list(); string(got) != string(want) {
			t.Errorf("list = %x, want %x", got, want)
		}
		assertCheckPrivateFile(t, path)
	})
}

// On a filesystem that keeps POSIX.1e lists (ext4, tmpfs, overlayfs), a parent
// with a default list hands it to every child; what the library creates as key
// material keeps neither list.
func TestPrivateCreate_DropsAnInheritedPOSIXList(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	mkdirExact(t, parent, 0o700)
	inherit := []posixACLEntry{
		{tag: posixTagUserObj, perm: 7, id: aclUndefinedID},
		{tag: posixTagUser, perm: 7, id: 4242},
		{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
		{tag: posixTagMask, perm: 7, id: aclUndefinedID},
		{tag: posixTagOther, perm: 0, id: aclUndefinedID},
	}
	if err := syscall.Setxattr(parent, xattrPOSIXDefaultACL, encodePOSIXACL(inherit), 0); err != nil {
		t.Skipf("this filesystem keeps no POSIX.1e default list: %v", err)
	}
	if err := CheckPrivateDir(parent); err != nil {
		t.Errorf("CheckPrivateDir(a parent with only a default list) = %v, want nil: a default list grants nothing on the folder itself", err)
	}

	dir := filepath.Join(parent, "keys")
	res, err := EnsurePrivateDir(dir)
	if err != nil || !res.Repaired {
		t.Fatalf("EnsurePrivateDir = %+v, %v; want Repaired and nil", res, err)
	}
	assertNoXattr(t, dir, xattrPOSIXACL)
	assertNoXattr(t, dir, xattrPOSIXDefaultACL)
	if err := CheckPrivateDir(dir); err != nil {
		t.Errorf("CheckPrivateDir(created) = %v, want nil", err)
	}

	key := filepath.Join(parent, "key")
	if _, err := WriteFile(t.Context(), key, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile under WithMode = %v", err)
	}
	assertNoXattr(t, key, xattrPOSIXACL)
	assertCheckPrivateFile(t, key)
}

// On OpenZFS with acltype=nfsv4 an inheritable named-user entry survives
// fchmod (measured); what the library creates as key material drops it. The
// test runs only where the temp directory serves system.nfs4_acl_xdr.
func TestPrivateCreate_DropsAnInheritedNFS4Entry(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	mkdirExact(t, parent, 0o700)
	if _, err := syscall.Getxattr(parent, xattrNFS4XDR, make([]byte, 1024)); err != nil {
		t.Skipf("this filesystem serves no %s: %v", xattrNFS4XDR, err)
	}
	stranger := uint32(os.Geteuid() + 1000)
	owner := [5]uint32{nfs4TypeAllow, 0, nfs4WhoIsSpecial, 0x001e01ff, nfs4WhoOwner}
	grant := [5]uint32{nfs4TypeAllow, nfs4FlagFileInherit | nfs4FlagDirectoryInherit, 0, 0x7, stranger}
	if err := syscall.Setxattr(parent, xattrNFS4XDR, buildNFS4List(owner, grant, zfsGroupTrivial, zfsEveryoneTrivial), 0); err != nil {
		t.Skipf("this filesystem refused an NFSv4 list: %v", err)
	}
	err := CheckPrivateDir(parent)
	if mt, ok := errors.AsType[*ModeTooOpenError](err); !ok || mt.Principals != PrincipalNamedUser {
		t.Errorf("CheckPrivateDir(parent granting uid %d) = %v, want a named-user refusal", stranger, err)
	}

	dir := filepath.Join(parent, "keys")
	res, err := EnsurePrivateDir(dir)
	if err != nil || !res.Repaired {
		t.Fatalf("EnsurePrivateDir = %+v, %v; want Repaired and nil", res, err)
	}
	if err := CheckPrivateDir(dir); err != nil {
		t.Errorf("CheckPrivateDir(created) = %v, want nil", err)
	}

	key := filepath.Join(parent, "key")
	if _, err := WriteFile(t.Context(), key, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile under WithMode = %v", err)
	}
	assertCheckPrivateFile(t, key)
	inner := filepath.Join(dir, "key")
	if _, err := WriteFile(t.Context(), inner, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile in the created folder = %v", err)
	}
	assertCheckPrivateFile(t, inner)
}

func assertNoXattr(t *testing.T, path, attr string) {
	t.Helper()
	if _, err := syscall.Getxattr(path, attr, make([]byte, 1024)); !errors.Is(err, syscall.ENODATA) {
		t.Errorf("getxattr %s = %v, want ENODATA", attr, err)
	}
}

func assertCheckPrivateFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := CheckPrivateFile(f); err != nil {
		t.Errorf("CheckPrivateFile(%s) = %v, want nil", filepath.Base(path), err)
	}
}
