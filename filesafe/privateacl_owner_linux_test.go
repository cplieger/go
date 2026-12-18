package filesafe

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// ownerFileInfo reports st as its Sys, standing in for a stat a chown landed
// before.
type ownerFileInfo struct {
	os.FileInfo
	st syscall.Stat_t
}

func (fi ownerFileInfo) Sys() any { return &fi.st }

// The key checks leave out the effective uid alone: an entry naming it is the
// owner's, and one naming the uid the stat reports counts, whatever that is.
func TestPrivateACLErr_LeavesOutTheEffectiveUID(t *testing.T) {
	f, _ := openFileAt(t, 0o600)
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	st := *fi.Sys().(*syscall.Stat_t)
	euid := uint32(os.Geteuid())
	st.Uid = euid + 4242
	for name, tc := range map[string]struct {
		named uint32
		want  error
	}{
		"an entry for the effective uid":      {named: euid},
		"an entry for the uid the stat names": {named: st.Uid, want: ErrModeTooOpen},
	} {
		t.Run(name, func(t *testing.T) {
			fakeXattrs(t, serveMany(map[string][]byte{xattrPOSIXACL: encodePOSIXACL([]posixACLEntry{
				{tag: posixTagUserObj, perm: 6, id: aclUndefinedID},
				{tag: posixTagUser, perm: 4, id: tc.named},
				{tag: posixTagGroupObj, perm: 0, id: aclUndefinedID},
				{tag: posixTagMask, perm: 4, id: aclUndefinedID},
				{tag: posixTagOther, perm: 0, id: aclUndefinedID},
			})}))
			err := privateACLErr(f, ownerFileInfo{FileInfo: fi, st: st}, "key")
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("privateACLErr = %v, want %v", err, tc.want)
			}
		})
	}
}
