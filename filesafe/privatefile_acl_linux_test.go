package filesafe

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
			f, _ := openFileAt(t, 0o600)
			fakeXattrs(t, serveMany(tc.lists))
			logged := captureDefault(t)
			if err := CheckPrivateFile(f); err != nil {
				t.Errorf("CheckPrivateFile = %v, want nil", err)
			}
			var want *Reach
			if tc.want != 0 {
				want = &Reach{Kind: ReachFile, Principals: tc.want}
			}
			assertWarnedReach(t, logged, warnPrivateFile, want)
		})
	}
}

// A list the judge cannot read or decode is reported as reach unproven, never
// refused: a key file's reach is the operator's call.
func TestCheckPrivateFile_ReportsAListItCannotEvaluateAsUnproven(t *testing.T) {
	tests := map[string]func(int, string, []byte) (int, error){
		"a string-principal list": serveMany(map[string][]byte{xattrNFS4ACL: []byte("string principals")}),
		"an undecodable XDR list": serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")}),
		"a read error":            func(int, string, []byte) (int, error) { return 0, syscall.EIO },
	}
	for name, read := range tests {
		t.Run(name, func(t *testing.T) {
			f, _ := openFileAt(t, 0o600)
			fakeXattrs(t, read)
			logged := captureDefault(t)
			if err := CheckPrivateFile(f); err != nil {
				t.Errorf("CheckPrivateFile = %v, want nil", err)
			}
			assertWarnedReach(t, logged, warnPrivateFile, &Reach{Kind: ReachUnproven})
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
			logged := captureDefault(t)
			if err := check(t, dir); err != nil {
				t.Errorf("an inherit-only grant: %v, want nil", err)
			}
			assertWarnedReach(t, logged, warnPrivateDir, &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser})
			_ = os.Chmod(dir, 0o700)

			_, removed := fakeXattrs(t, serveMany(named))
			logged = captureDefault(t)
			if err := check(t, dir); err != nil {
				t.Errorf("a named-user grant: %v, want nil", err)
			}
			assertWarnedReach(t, logged, warnPrivateDir, &Reach{Kind: ReachDir, Principals: PrincipalNamedUser})
			if len(*removed) != 0 {
				t.Errorf("removed %v from a found directory, want nothing removed", *removed)
			}
			if got := permOf(t, dir); got != 0o700 {
				t.Errorf("mode = %#o, want 0700", got)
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
			if dropped, err := dropInheritedACL(f, tc.dir); err != nil || dropped != tc.wantDropped {
				t.Fatalf("dropInheritedACL = (%v, %v), want (%v, nil)", dropped, err, tc.wantDropped)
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

// An access list the drop cannot read or decode, or whose change the
// filesystem refuses with EPERM, is left as it is with no error: the reach
// reports what that list grants.
func TestDropInheritedACL_LeavesWhatTheReachReports(t *testing.T) {
	inherited := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}
	tests := map[string]struct {
		read   func(int, string, []byte) (int, error)
		set    func(int, string, []byte) error
		remove func(int, string) error
	}{
		"an undecodable XDR list": {read: serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")})},
		"a string-principal list": {read: serveMany(map[string][]byte{xattrNFS4ACL: []byte("string principals")})},
		"an unreadable list":      {read: func(int, string, []byte) (int, error) { return 0, syscall.EIO }},
		"a refused NFSv4 rewrite": {read: serveMany(inherited), set: func(int, string, []byte) error { return syscall.EPERM }},
		"a refused POSIX.1e removal": {
			read:   serveMany(map[string][]byte{xattrPOSIXACL: encodePOSIXACL(posixMasked)}),
			remove: func(int, string) error { return syscall.EPERM },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f, _ := openFileAt(t, 0o600)
			sets, _ := fakeXattrs(t, tc.read)
			if tc.set != nil {
				fsetxattrFn = tc.set
			}
			if tc.remove != nil {
				fremovexattrFn = tc.remove
			}
			if dropped, err := dropInheritedACL(f, false); dropped || err != nil {
				t.Errorf("dropInheritedACL = (%v, %v), want (false, nil)", dropped, err)
			}
			if len(sets) != 0 {
				t.Errorf("wrote %v, want nothing written", sets)
			}
		})
	}
}

// Every other failure is returned, beside whether the drop had already
// changed a list. A directory's default list is never left behind silently.
func TestDropInheritedACL_ReturnsOtherFailures(t *testing.T) {
	inherited := buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)
	t.Run("a failed NFSv4 rewrite", func(t *testing.T) {
		f, _ := openFileAt(t, 0o600)
		fakeXattrs(t, serveMany(map[string][]byte{xattrNFS4XDR: inherited}))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EIO }
		if dropped, err := dropInheritedACL(f, false); dropped || !errors.Is(err, syscall.EIO) {
			t.Errorf("dropInheritedACL = (%v, %v), want (false, EIO)", dropped, err)
		}
	})
	t.Run("a failed rewrite after the default list went", func(t *testing.T) {
		f, _ := openFileAt(t, 0o600)
		_, removed := fakeXattrs(t, serveMany(map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(posixMasked), xattrNFS4XDR: inherited}))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EIO }
		if dropped, err := dropInheritedACL(f, true); !dropped || !errors.Is(err, syscall.EIO) {
			t.Errorf("dropInheritedACL = (%v, %v), want (true, EIO): the default list was removed", dropped, err)
		}
		if !slices.Equal(*removed, []string{xattrPOSIXDefaultACL}) {
			t.Errorf("removed %v, want the default list", *removed)
		}
	})
	t.Run("a refused default-list removal", func(t *testing.T) {
		f, _ := openFileAt(t, 0o600)
		fakeXattrs(t, serveMany(map[string][]byte{xattrPOSIXDefaultACL: encodePOSIXACL(posixMasked)}))
		fremovexattrFn = func(int, string) error { return syscall.EPERM }
		if dropped, err := dropInheritedACL(f, true); dropped || !errors.Is(err, syscall.EPERM) {
			t.Errorf("dropInheritedACL = (%v, %v), want (false, EPERM)", dropped, err)
		}
	})
}

// A hard failure of the drop fails the create form that ran it.
func TestPrivateCreate_FailsWhenTheDropFails(t *testing.T) {
	inherited := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}
	failSet := func(t *testing.T) {
		t.Helper()
		fakeXattrs(t, serveMany(inherited))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EIO }
	}
	t.Run("EnsurePrivateDir", func(t *testing.T) {
		failSet(t)
		if _, err := EnsurePrivateDir(filepath.Join(t.TempDir(), "keys")); !errors.Is(err, syscall.EIO) {
			t.Errorf("EnsurePrivateDir = %v, want EIO", err)
		}
	})
	// The folder the failed start created is removed, so the next start
	// creates it again rather than finding it with its lists unseen.
	for name, ensure := range map[string]func(t *testing.T, dir string) (PrivateDirResult, error){
		"EnsurePrivateDir, two starts": func(_ *testing.T, dir string) (PrivateDirResult, error) {
			return EnsurePrivateDir(filepath.Join(dir, "keys"))
		},
		"EnsurePrivateDirInRoot, two starts": func(t *testing.T, dir string) (PrivateDirResult, error) {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			return EnsurePrivateDirInRoot(root, "keys")
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Run("first", func(t *testing.T) {
				failSet(t)
				if _, err := ensure(t, dir); !errors.Is(err, syscall.EIO) {
					t.Fatalf("first start = %v, want EIO", err)
				}
				assertNotExist(t, filepath.Join(dir, "keys"))
			})
			res, err := ensure(t, dir)
			if err != nil || !res.Created {
				t.Errorf("second start = (%+v, %v), want the folder created again", res, err)
			}
		})
	}
	t.Run("WriteFile under WithMode", func(t *testing.T) {
		failSet(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "key")
		_, err := WriteFile(t.Context(), path, []byte("k"), WithMode(0o600))
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseTempCreate || !errors.Is(err, syscall.EIO) {
			t.Errorf("WriteFile = %v, want a *WriteError at PhaseTempCreate matching EIO", err)
		}
		assertNotExist(t, path)
		assertNoTempLeak(t, dir)
	})
}

// A created key folder or WithMode temp whose inherited list the filesystem
// will not rewrite (OpenZFS answers EPERM to a non-root owner) is created
// anyway, and what the list still grants is reported and warned once.
// Serial: captureDefault.
func TestPrivateCreate_ReportsWhatTheDropLeft(t *testing.T) {
	inherited := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}
	for name, refuse := range map[string]bool{"the drop refused": true, "the list still granting after the drop": false} {
		t.Run(name, func(t *testing.T) {
			t.Run("EnsurePrivateDir", func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "keys")
				fakeXattrs(t, serveMany(inherited))
				if refuse {
					fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
				}
				logged := captureDefault(t)
				want := &Reach{Kind: ReachDir, Principals: PrincipalNamedUser}
				res, err := EnsurePrivateDir(dir)
				if err != nil || !res.Created || !sameReach(res.Reach, want) || res.Mode != privateDirMode || res.Repaired == refuse {
					t.Errorf("EnsurePrivateDir = (%+v, %v), want created at 0700 with Reach %v, Repaired %v (the list rewritten)", res, err, want, !refuse)
				}
				assertWarnedReach(t, logged, warnPrivateDir, want)
			})
			t.Run("WriteFile under WithMode", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "key")
				fakeXattrs(t, serveMany(inherited))
				if refuse {
					fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
				}
				logged := captureDefault(t)
				want := &Reach{Kind: ReachFile, Principals: PrincipalNamedUser}
				res, err := WriteFile(t.Context(), path, []byte("k"), WithMode(0o600))
				if err != nil || !sameReach(res.Reach, want) {
					t.Fatalf("WriteFile = (%+v, %v), want Reach %v", res, err, want)
				}
				assertWarnedReach(t, logged, warnPrivateFile, want)
				assertContent(t, path, "k")
			})
		})
	}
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
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		if _, reset, err := nfs4TrivialList(list); err != nil || reset {
			return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
		}
		return orig(f, want, name)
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
		assertKeyReach(t, path, nil)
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
		{tag: posixTagUser, perm: 7, id: strangerUID},
		{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
		{tag: posixTagMask, perm: 7, id: aclUndefinedID},
		{tag: posixTagOther, perm: 0, id: aclUndefinedID},
	}
	if err := syscall.Setxattr(parent, xattrPOSIXDefaultACL, encodePOSIXACL(inherit), 0); err != nil {
		t.Skipf("this filesystem keeps no POSIX.1e default list: %v", err)
	}
	reach, err := CheckDataDir(parent)
	if err != nil {
		t.Fatalf("CheckDataDir(a parent with only a default list) = %v, want nil", err)
	}
	// A default list grants nothing on the folder itself, only on what is
	// created in it.
	assertInherit(t, reach, &Reach{Kind: ReachDir, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser})

	dir := filepath.Join(parent, "keys")
	res, err := EnsurePrivateDir(dir)
	if err != nil || !res.Repaired || res.Reach != nil {
		t.Fatalf("EnsurePrivateDir = %+v, %v; want Repaired, no reach and nil", res, err)
	}
	assertNoXattr(t, dir, xattrPOSIXACL)
	assertNoXattr(t, dir, xattrPOSIXDefaultACL)

	key := filepath.Join(parent, "key")
	if _, err := WriteFile(t.Context(), key, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile under WithMode = %v", err)
	}
	assertNoXattr(t, key, xattrPOSIXACL)
	assertKeyReach(t, key, nil)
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
	if reach, err := CheckDataDir(parent); err != nil || reach == nil || reach.Principals&PrincipalNamedUser == 0 {
		t.Errorf("CheckDataDir(parent granting uid %d) = (%v, %v), want a named-user reach", stranger, reach, err)
	}

	// As root the drop works. As a non-root owner OpenZFS refuses it with
	// EPERM (measured), and the entry it leaves is reported, never refused: a
	// folder child keeps the grant's FILE_INHERIT and DIRECTORY_INHERIT.
	var wantDir, wantFile *Reach
	if os.Geteuid() != 0 {
		wantDir = &Reach{Kind: ReachDir, Principals: PrincipalNamedUser, FileInheritance: PrincipalNamedUser, DirInheritance: PrincipalNamedUser}
		wantFile = &Reach{Kind: ReachFile, Principals: PrincipalNamedUser}
	}
	dir := filepath.Join(parent, "keys")
	logged := captureDefault(t)
	res, err := EnsurePrivateDir(dir)
	if err != nil || !sameReach(res.Reach, wantDir) {
		t.Fatalf("EnsurePrivateDir = %+v, %v; want Reach %v", res, err, wantDir)
	}
	assertWarnedReach(t, logged, warnPrivateDir, wantDir)
	t.Logf("euid %d: created folder reach %v", os.Geteuid(), res.Reach)

	key := filepath.Join(parent, "key")
	if _, err := WriteFile(t.Context(), key, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile under WithMode = %v", err)
	}
	assertKeyReach(t, key, wantFile)
	inner := filepath.Join(dir, "key")
	if _, err := WriteFile(t.Context(), inner, []byte("k"), WithMode(0o600)); err != nil {
		t.Fatalf("WriteFile in the created folder = %v", err)
	}
	assertKeyReach(t, inner, wantFile)
}

func assertNoXattr(t *testing.T, path, attr string) {
	t.Helper()
	if _, err := syscall.Getxattr(path, attr, make([]byte, 1024)); !errors.Is(err, syscall.ENODATA) {
		t.Errorf("getxattr %s = %v, want ENODATA", attr, err)
	}
}

// assertKeyReach requires CheckDataFile's reach of the file at path to be
// want.
func assertKeyReach(t *testing.T, path string, want *Reach) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reach, err := CheckDataFile(f)
	if err != nil || !sameReach(reach, want) {
		t.Errorf("CheckDataFile(%s) = (%v, %v), want (%v, nil)", filepath.Base(path), reach, err, want)
	}
	if reach != nil {
		t.Logf("euid %d: %s reach %v", os.Geteuid(), filepath.Base(path), reach)
	}
}

// A pending file warns about its staging reach once, after the staging setup,
// and its commit warns again only when the final reach differs. A probe
// under WithMode reports what the drop left instead of failing at create
// (pg-autodump's "create probe file: operation not permitted"). Serial:
// captureDefault.
func TestPrivateCreate_PendingFileAndProbeReportTheDropLeft(t *testing.T) {
	inherited := map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)}
	named := &Reach{Kind: ReachFile, Principals: PrincipalNamedUser}
	t.Run("NewPendingFile, the same reach at commit", func(t *testing.T) {
		fakeXattrs(t, serveMany(inherited))
		fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
		logged := captureDefault(t)
		pf, err := NewPendingFile(t.Context(), filepath.Join(t.TempDir(), "key"), WithMode(0o600))
		if err != nil {
			t.Fatalf("NewPendingFile = %v, want nil", err)
		}
		assertWarnedReach(t, logged, warnPrivateFile, named)
		if res, err := writeAndCommit(t.Context(), pf, []byte("k")); err != nil || !sameReach(res.Reach, named) {
			t.Fatalf("Commit = (%+v, %v), want Reach %v", res, err, named)
		}
		assertWarnedReach(t, logged, warnPrivateFile, named)
	})
	t.Run("NewPendingFileInRoot, another reach at commit", func(t *testing.T) {
		root, _ := openTestRoot(t)
		logged := captureDefault(t)
		pf, err := NewPendingFileInRoot(t.Context(), root, "key", WithMode(0o644))
		if err != nil {
			t.Fatalf("NewPendingFileInRoot = %v, want nil", err)
		}
		assertWarnedReach(t, logged, warnPrivateFile, nil)
		res, err := writeAndCommit(t.Context(), pf, []byte("k"))
		if err != nil || res.Reach == nil {
			t.Fatalf("Commit = (%+v, %v), want the 0644 reach", res, err)
		}
		assertWarnedReach(t, logged, warnPrivateFile, res.Reach)
	})
	t.Run("NewPendingFile, another wide reach at commit", func(t *testing.T) {
		list := inherited
		fakeXattrs(t, func(fd int, name string, dest []byte) (int, error) { return serveMany(list)(fd, name, dest) })
		fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
		logged := captureDefault(t)
		pf, err := NewPendingFile(t.Context(), filepath.Join(t.TempDir(), "key"), WithMode(0o600))
		if err != nil {
			t.Fatalf("NewPendingFile = %v, want nil", err)
		}
		assertWarnedReach(t, logged, warnPrivateFile, named)
		list = map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, strangerGroupRead, zfsGroupTrivial, zfsEveryoneTrivial)}
		want := &Reach{Kind: ReachFile, Principals: PrincipalNamedUser | PrincipalNamedGroup}
		if res, err := writeAndCommit(t.Context(), pf, []byte("k")); err != nil || !sameReach(res.Reach, want) {
			t.Fatalf("Commit = (%+v, %v), want Reach %v", res, err, want)
		}
		if got := logged.CountLevelExact(slog.LevelWarn, warnPrivateFile); got != 2 {
			t.Errorf("%d warnings, want 2: the staging reach, then the commit's other one", got)
		}
	})
	for _, inRoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("ProbeWritable, in root %v", inRoot), func(t *testing.T) {
			fakeXattrs(t, serveMany(inherited))
			fsetxattrFn = func(int, string, []byte) error { return syscall.EPERM }
			logged := captureDefault(t)
			dir := t.TempDir()
			var res ProbeResult
			var err error
			if inRoot {
				root, rerr := os.OpenRoot(dir)
				if rerr != nil {
					t.Fatal(rerr)
				}
				t.Cleanup(func() { _ = root.Close() })
				res, err = ProbeWritableInRoot(t.Context(), root, ".", WithMode(0o600))
			} else {
				res, err = ProbeWritable(t.Context(), dir, WithMode(0o600))
			}
			if err != nil || !res.OK() || !sameReach(res.Reach, named) {
				t.Fatalf("probe = (%+v, %v), want OK with Reach %v", res, err, named)
			}
			assertWarnedReach(t, logged, warnPrivateFile, named)
			assertNoTempLeak(t, dir)
		})
	}
}
