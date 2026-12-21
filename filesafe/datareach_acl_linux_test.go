package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// stubFSMagic makes every filesystem query answer magic and err.
func stubFSMagic(t *testing.T, magic uint32, err error) {
	t.Helper()
	orig := fsMagicFn
	t.Cleanup(func() { fsMagicFn = orig })
	fsMagicFn = func(int) (uint32, error) { return magic, err }
}

func TestDataForms_ReportTheAccessControlList(t *testing.T) {
	nfs4 := func(entries ...[5]uint32) map[string][]byte {
		return map[string][]byte{xattrNFS4XDR: buildNFS4List(entries...)}
	}
	tests := map[string]struct {
		lists map[string][]byte
		want  PrincipalClass
		// heirs is what a directory's inheritable entries hand both kinds
		// of child; a file inherits nothing.
		heirs PrincipalClass
	}{
		"the trivial NFSv4 list":   {lists: nfs4(zfsOwnerFull, zfsGroupTrivial, zfsEveryoneTrivial)},
		"an NFSv4 named group":     {lists: nfs4(zfsOwnerFull, strangerGroupRead, zfsGroupTrivial, zfsEveryoneTrivial), want: PrincipalNamedGroup},
		"an NFSv4 named user":      {lists: nfs4(zfsOwnerFull, strangerRW, zfsGroupTrivial, everyoneRead), want: PrincipalNamedUser | PrincipalEveryone},
		"an inherit-only entry":    {lists: nfs4(zfsOwnerFull, strangerInheritRWX, zfsGroupTrivial, zfsEveryoneTrivial), heirs: PrincipalNamedUser},
		"an inherited named entry": {lists: nfs4(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial), want: PrincipalNamedUser},
		"a POSIX.1e masked user":   {lists: map[string][]byte{xattrPOSIXACL: encodePOSIXACL(posixMasked)}},
	}
	for name, tc := range tests {
		t.Run(name+" on a directory", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, 0o700)
			fakeXattrs(t, serveMany(tc.lists))
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			want := reachOf(ReachDir, tc.want)
			if tc.heirs != 0 {
				want = &Reach{Kind: ReachDir, Principals: tc.want, FileInheritance: tc.heirs, DirInheritance: tc.heirs}
			}
			assertReach(t, got, want)
		})
		t.Run(name+" on a file", func(t *testing.T) {
			f, _ := openFileAt(t, 0o600)
			fakeXattrs(t, serveMany(tc.lists))
			got, err := CheckDataFile(f)
			if err != nil {
				t.Fatalf("CheckDataFile = %v, want nil", err)
			}
			assertReach(t, got, reachOf(ReachFile, tc.want))
		})
	}
}

// reachOf is the expected report for classes, nil for none.
func reachOf(kind ReachKind, classes PrincipalClass) *Reach {
	if classes == 0 {
		return nil
	}
	return &Reach{Kind: kind, Principals: classes}
}

// A data path whose reach cannot be shown warns as unproven and is never
// refused, unlike a key path.
func TestDataForms_ReportAReachTheyCannotShowAsUnproven(t *testing.T) {
	tests := map[string]struct {
		read  func(int, string, []byte) (int, error)
		magic uint32
		fsErr error
		mode  PrincipalClass
	}{
		"a string-principal list": {read: serveMany(map[string][]byte{xattrNFS4ACL: []byte("string principals")})},
		"an undecodable XDR list": {read: serveMany(map[string][]byte{xattrNFS4XDR: []byte("not an acl")})},
		"a read error":            {read: func(int, string, []byte) (int, error) { return 0, syscall.EIO }},
		"a seccomp ENOSYS":        {read: func(int, string, []byte) (int, error) { return 0, syscall.ENOSYS }},
		"a FAT filesystem":        {read: serveMany(nil), magic: msdosMagic},
		"an exFAT filesystem":     {read: serveMany(nil), magic: exfatMagic},
		"an SMB filesystem":       {read: serveMany(nil), magic: smbMagic},
		"a CIFS filesystem":       {read: serveMany(nil), magic: cifsMagic},
		"an SMB2 filesystem":      {read: serveMany(nil), magic: smb2Magic},
		"no filesystem answer":    {read: serveMany(nil), fsErr: syscall.ENOSYS},
		"a mode that shows reach": {read: func(int, string, []byte) (int, error) { return 0, syscall.EIO }, mode: PrincipalGroupBits},
	}
	for name, tc := range tests {
		perm := os.FileMode(0o700)
		if tc.mode != 0 {
			perm = 0o750
		}
		t.Run(name+" on a directory", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			mkdirExact(t, dir, perm)
			fakeXattrs(t, tc.read)
			if tc.magic != 0 || tc.fsErr != nil {
				stubFSMagic(t, tc.magic, tc.fsErr)
			}
			got, err := CheckDataDir(dir)
			if err != nil {
				t.Fatalf("CheckDataDir = %v, want nil", err)
			}
			assertReach(t, got, &Reach{Kind: ReachUnproven, Principals: tc.mode})
		})
		t.Run(name+" on a file", func(t *testing.T) {
			f, _ := openFileAt(t, perm&^0o111)
			fakeXattrs(t, tc.read)
			if tc.magic != 0 || tc.fsErr != nil {
				stubFSMagic(t, tc.magic, tc.fsErr)
			}
			got, err := CheckDataFile(f)
			if err != nil {
				t.Fatalf("CheckDataFile = %v, want nil", err)
			}
			assertReach(t, got, &Reach{Kind: ReachUnproven, Principals: tc.mode})
		})
	}
}

// EnsureDataDir leaves a created directory's inherited entries to the
// operator and reports them.
func TestEnsureDataDir_KeepsInheritedEntries(t *testing.T) {
	sets, removed := fakeXattrs(t, serveMany(map[string][]byte{
		xattrNFS4XDR: buildNFS4List(zfsOwnerFull, strangerInherited, zfsGroupTrivial, zfsEveryoneTrivial),
	}))
	got, err := EnsureDataDir(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("EnsureDataDir = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachDir, Principals: PrincipalNamedUser})
	if len(sets) != 0 || len(*removed) != 0 {
		t.Errorf("list writes = %v, removals = %v, want none", sets, *removed)
	}
}

func TestFSMagicReadsTheKernel(t *testing.T) {
	f, _ := openFileAt(t, 0o600)
	err := withFD(f, func(fd int) error {
		magic, err := fsMagicFn(fd)
		if err == nil && magic == 0 {
			return errors.New("fstatfs answered magic 0")
		}
		return err
	})
	if err != nil {
		t.Fatalf("fsMagicFn = %v, want the filesystem's magic", err)
	}
	if !modesEnforced(f) {
		t.Errorf("modesEnforced(t.TempDir()) = false, want true: the test temp dir is a mode-storing filesystem")
	}
}
