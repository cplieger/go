package filesafe

import (
	"os"
	"path/filepath"
	"testing"
)

// The mode's group and other fields count only where no list is decoded: a
// POSIX.1e or NFSv4 list's own classes answer, and a mask alone grants nothing.
func TestDataForms_ReadTheModeAsTheListGovernsIt(t *testing.T) {
	stranger := strangerUID
	zfsGroupReadExec := [5]uint32{nfs4TypeAllow, nfs4FlagIdentifierGroup, nfs4WhoIsSpecial, nfs4TrivialMask | 0x21, nfs4WhoGroup}
	posix := func(group, mask, other uint16) map[string][]byte {
		return map[string][]byte{xattrPOSIXACL: encodePOSIXACL([]posixACLEntry{
			{tag: posixTagUserObj, perm: 7, id: aclUndefinedID},
			{tag: posixTagUser, perm: 4, id: stranger},
			{tag: posixTagGroupObj, perm: group, id: aclUndefinedID},
			{tag: posixTagMask, perm: mask, id: aclUndefinedID},
			{tag: posixTagOther, perm: other, id: aclUndefinedID},
		})}
	}
	tests := map[string]struct {
		mode  os.FileMode
		lists map[string][]byte
		want  PrincipalClass
	}{
		"no list, group bits":                 {mode: 0o740, want: PrincipalGroupBits},
		"no list, other bits":                 {mode: 0o704, want: PrincipalOtherBits},
		"a POSIX.1e mask over a closed group": {mode: 0o740, lists: posix(0, 4, 0), want: PrincipalNamedUser},
		"a POSIX.1e group within the mask":    {mode: 0o740, lists: posix(4, 4, 0), want: PrincipalNamedUser | PrincipalOwningGroup},
		"a POSIX.1e other entry":              {mode: 0o744, lists: posix(0, 4, 4), want: PrincipalNamedUser | PrincipalEveryone},
		"a POSIX.1e mask of nothing":          {mode: 0o700, lists: posix(4, 0, 0)},
		"an NFSv4 list answers alone":         {mode: 0o750, lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupReadExec, zfsEveryoneTrivial)}, want: PrincipalOwningGroup},
	}
	for name, tc := range tests {
		t.Run(name+" on a directory", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, tc.mode)
			fakeXattrs(t, serveMany(tc.lists))
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			assertReach(t, got, reachOf(ReachDir, tc.want))
		})
		t.Run(name+" on a file", func(t *testing.T) {
			f, _ := openFileAt(t, tc.mode&^0o111)
			fakeXattrs(t, serveMany(tc.lists))
			got, err := CheckDataFile(f)
			if err != nil {
				t.Fatalf("CheckDataFile = %v, want nil", err)
			}
			assertReach(t, got, reachOf(ReachFile, tc.want))
		})
	}
}
