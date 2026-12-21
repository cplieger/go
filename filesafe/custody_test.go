package filesafe

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestCustodyError_Renders(t *testing.T) {
	t.Parallel()
	const prefix = "filesafe: not under this process's exclusive control: "
	const hint = ". If that user is already privileged on this host, declare the user as trusted"
	tests := []struct {
		name string
		err  *CustodyError
		want string
	}{
		{
			name: "owner",
			err:  &CustodyError{Kind: CustodyOwner, Depth: 2, Principal: PrincipalNamedUser, ID: 4242, hint: true},
			want: prefix + "the directory at depth 2 is owned by uid 4242 rather than the effective uid or root, so its permissions are that user's to change" + hint,
		},
		{
			name: "owner_unreported",
			err:  &CustodyError{Kind: CustodyOwner, Depth: 1, ID: -1, subject: subjectComponent},
			want: prefix + "the component at depth 1 has no ownership information",
		},
		{
			name: "writer_group",
			err:  &CustodyError{Kind: CustodyWriter, Depth: 3, Principal: PrincipalOwningGroup, ID: 100, Mode: os.ModeDir | 0o775},
			want: prefix + "the directory at depth 3, mode 0775, can be modified by gid 100",
		},
		{
			name: "writer_sticky_protected_dir",
			err:  &CustodyError{Kind: CustodyWriter, Depth: 1, Principal: PrincipalEveryone, ID: -1, Mode: os.ModeDir | os.ModeSticky | 0o777},
			want: prefix + "the directory at depth 1, mode 0777, can be modified by everyone, and the sticky bit stops another principal renaming the directory away but not creating entries inside it",
		},
		{
			name: "writer_entry",
			err:  &CustodyError{Kind: CustodyWriter, Principal: PrincipalNamedUser, ID: 7, subject: subjectEntry, hint: true},
			want: prefix + "the entry is writable by uid 7" + hint,
		},
		{
			name: "sticky_control",
			err:  &CustodyError{Kind: CustodyStickyControl, Depth: 1, Principal: PrincipalNamedGroup, ID: 9, Mode: os.ModeDir | os.ModeSticky | 0o777},
			want: prefix + "the directory at depth 1, mode 0777, is sticky, but its access-control list lets gid 9 take its ownership or rewrite that list, and either removes the protection the sticky bit was providing",
		},
		{
			name: "inherited_writer_owning_group",
			err:  &CustodyError{Kind: CustodyInheritedWriter, Depth: 2, Principal: PrincipalOwningGroup, ID: -1, Mode: os.ModeDir | 0o750},
			want: prefix + "the directory at depth 2, mode 0750, lets the owning group modify what is created in it through an inheritable access-control entry",
		},
		{
			name: "inherited_writer_named_group",
			err:  &CustodyError{Kind: CustodyInheritedWriter, Depth: 2, Principal: PrincipalNamedGroup, ID: 4343, Mode: os.ModeDir | 0o750},
			want: prefix + "the directory at depth 2, mode 0750, lets gid 4343 modify what is created in it through an inheritable access-control entry",
		},
		{
			name: "inherited_writer_named_group_id_minus_one",
			err:  &CustodyError{Kind: CustodyInheritedWriter, Depth: 1, Principal: PrincipalNamedGroup, ID: -1, Mode: os.ModeDir | 0o750},
			want: prefix + "the directory at depth 1, mode 0750, lets gid -1 modify what is created in it through an inheritable access-control entry",
		},
		{
			name: "inherited_writer_named_group_sign_extended_id",
			err:  &CustodyError{Kind: CustodyInheritedWriter, Depth: 1, Principal: PrincipalNamedGroup, ID: -294967296, Mode: os.ModeDir | 0o750},
			want: prefix + "the directory at depth 1, mode 0750, lets gid -294967296 modify what is created in it through an inheritable access-control entry",
		},
		{
			name: "link_owner",
			err:  &CustodyError{Kind: CustodyLinkOwner, Depth: 2, Principal: PrincipalNamedUser, ID: 12345, subject: subjectLink},
			want: prefix + "the symlink at depth 2 is owned by uid 12345 inside a sticky directory others can write, so that user can repoint it at a tree of their choosing",
		},
		{
			name: "not_directory",
			err:  &CustodyError{Kind: CustodyNotDirectory, Depth: 4, ID: -1, subject: subjectComponent},
			want: prefix + "the component at depth 4 is not a directory",
		},
		{
			name: "symlink_entry",
			err:  &CustodyError{Kind: CustodySymlinkEntry, ID: -1, subject: subjectEntry},
			want: prefix + "the entry is a symlink, which will not be executed",
		},
		{
			name: "loop",
			err:  &CustodyError{Kind: CustodyLoop, Depth: 2, ID: -1, subject: subjectLink, cause: syscall.ELOOP},
			want: prefix + "the symlink at depth 2 has not resolved after 40 symbolic links: " + syscall.ELOOP.Error(),
		},
		{
			name: "unreadable",
			err:  &CustodyError{Kind: CustodyUnreadable, Depth: 1, ID: -1, cause: syscall.EIO},
			want: prefix + "the directory at depth 1 could not be judged: " + syscall.EIO.Error(),
		},
		{
			name: "examine_workdir",
			err:  &CustodyError{Kind: CustodyExamine, ID: -1, subject: subjectWorkdir, cause: syscall.ENOENT},
			want: prefix + "the working directory could not be examined: " + syscall.ENOENT.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() =\n%q\nwant\n%q", got, tt.want)
			}
			if !errors.Is(tt.err, ErrNoCustody) {
				t.Error("errors.Is(err, ErrNoCustody) = false")
			}
			if tt.err.cause != nil && !errors.Is(tt.err, tt.err.cause) {
				t.Errorf("errors.Is(err, %v) = false", tt.err.cause)
			}
		})
	}
}

func TestCustodyKind_String(t *testing.T) {
	t.Parallel()
	for k, want := range map[CustodyKind]string{
		CustodyOwner: "owner", CustodyWriter: "writer", CustodyStickyControl: "sticky control",
		CustodyLinkOwner: "link owner", CustodyNotDirectory: "not a directory", CustodySymlinkEntry: "symlink entry",
		CustodyLoop: "symlink loop", CustodyUnreadable: "unreadable access-control list", CustodyExamine: "examine",
		0: "CustodyKind(0)",
	} {
		if got := k.String(); got != want {
			t.Errorf("CustodyKind(%d).String() = %q, want %q", uint8(k), got, want)
		}
	}
}

func TestErrCustodyUnsupported_WrapsErrUnsupported(t *testing.T) {
	t.Parallel()
	if !errors.Is(ErrCustodyUnsupported, errors.ErrUnsupported) {
		t.Error("ErrCustodyUnsupported does not wrap errors.ErrUnsupported")
	}
}
