package filesafe

import (
	"path/filepath"
	"testing"
)

// A WithDataMode write keeps the staged file's inherited entries, which only
// a key write drops, and reports what they grant.
func TestWithDataMode_ReportsTheAccessControlList(t *testing.T) {
	for name, tc := range map[string]struct {
		lists map[string][]byte
		want  *Reach
	}{
		"an inherited named user": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial)},
			want:  &Reach{Kind: ReachFile, Principals: PrincipalNamedUser},
		},
		"the trivial list": {
			lists: map[string][]byte{xattrNFS4XDR: buildNFS4List(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)},
		},
		"an undecodable list": {
			lists: map[string][]byte{xattrNFS4XDR: []byte("not an acl")},
			want:  &Reach{Kind: ReachUnproven},
		},
	} {
		for _, form := range writeForms() {
			t.Run(name+" "+form.name, func(t *testing.T) {
				sets, removed := fakeXattrs(t, serveMany(tc.lists))
				root, dir := openTestRoot(t)
				res, err := form.write(t.Context(), root, dir, "data", []byte("x"), WithDataMode(0o600))
				if err != nil {
					t.Fatalf("%s = %v, want nil", form.name, err)
				}
				assertReach(t, res.Reach, tc.want)
				if len(sets) != 0 || len(*removed) != 0 {
					t.Errorf("list writes = %v, removals = %v, want none", sets, *removed)
				}
				assertContent(t, filepath.Join(dir, "data"), "x")
			})
		}
	}
}
