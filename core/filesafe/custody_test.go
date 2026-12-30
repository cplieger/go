package filesafe

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// wantCustody fails unless err is a *CustodyError of kind wrapping
// ErrNoCustody, located at at's physical depth when at is not "", and
// rendering no part of the temp tree at any verb.
func wantCustody(t *testing.T, err error, kind CustodyKind, at string) *CustodyError {
	t.Helper()
	ce, ok := errors.AsType[*CustodyError](err)
	if !ok || !errors.Is(err, ErrNoCustody) {
		t.Fatalf("error = %v, want a *CustodyError wrapping ErrNoCustody", err)
	}
	if ce.Kind != kind {
		t.Errorf("Kind = %v, want %v (%v)", ce.Kind, kind, err)
	}
	if at != "" {
		if want := depthOf(mustEval(t, at)); ce.Depth != want {
			t.Errorf("Depth = %d, want %d, the depth of %s (%v)", ce.Depth, want, at, err)
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, err); strings.Contains(got, os.TempDir()) {
			t.Errorf("%s of the refusal = %q, want no path", verb, got)
		}
	}
	return ce
}

// wantPrincipal fails unless ce names class and id.
func wantPrincipal(t *testing.T, ce *CustodyError, class PrincipalClass, id int64) {
	t.Helper()
	if ce.Principal != class || ce.ID != id {
		t.Errorf("Principal, ID = %v, %d, want %v, %d (%v)", ce.Principal, ce.ID, class, id, ce)
	}
}

// An ordinary private directory under the system temp root passes, including
// the world-writable sticky ancestor every such path has.
func TestCheckCustody_AcceptsATreeOnlyThisProcessCanWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tools", "pkg-versions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := (Trust{}).CheckCustody(dir, true); err != nil {
		t.Fatalf("CheckCustody refused a private tree: %v", err)
	}

	sticky := false
	for component := mustEval(t, dir); ; component = filepath.Dir(component) {
		fi, err := os.Lstat(component)
		if err != nil {
			t.Fatalf("lstat %s: %v", component, err)
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky != 0 {
			sticky = true
		}
		if component == "/" {
			break
		}
	}
	if !sticky {
		t.Skip("no world-writable sticky ancestor on this system, so the exemption is untested here")
	}
}

// A non-owner write anywhere on the chain refuses: a principal who can write
// a parent renames the tree away and puts its own at that name.
func TestCheckCustody_RefusesAWritableComponent(t *testing.T) {
	const strangerGID = 65500
	tests := map[string]struct {
		mode  os.FileMode
		chgrp bool
		class PrincipalClass
		id    int64
	}{
		"group writable by a group that is not root": {mode: 0o775, chgrp: true, class: PrincipalOwningGroup, id: strangerGID},
		"other writable": {mode: 0o757, class: PrincipalEveryone, id: -1},
		// The group comes first: writersOf lists it before everyone.
		"both writable, the group reported first":      {mode: 0o777, chgrp: true, class: PrincipalOwningGroup, id: strangerGID},
		"group write only by a group that is not root": {mode: 0o720, chgrp: true, class: PrincipalOwningGroup, id: strangerGID},
	}
	for name, tc := range tests {
		for _, depth := range []string{"the root itself", "a parent"} {
			t.Run(name+", "+depth, func(t *testing.T) {
				base := t.TempDir()
				parent := filepath.Join(base, "tools")
				root := filepath.Join(parent, "pkg-versions")
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				offender := root
				if depth == "a parent" {
					offender = parent
				}
				if tc.chgrp {
					if err := os.Chown(offender, -1, strangerGID); err != nil {
						t.Skipf("cannot hand %s to gid %d (%v), so a group grant to a stranger is untestable here", offender, strangerGID, err)
					}
				}
				if err := os.Chmod(offender, tc.mode); err != nil {
					t.Fatalf("chmod %s: %v", offender, err)
				}

				ce := wantCustody(t, (Trust{}).CheckCustody(root, true), CustodyWriter, offender)
				wantPrincipal(t, ce, tc.class, tc.id)
				if ce.Mode.Perm() != tc.mode {
					t.Errorf("Mode = %v, want %v", ce.Mode, tc.mode)
				}
			})
		}
	}
}

// Group 0 is a stranger above the root too: a non-root member could rename
// the root within a 0775 parent and plant its own.
func TestCheckCustody_TrustsNoGroup(t *testing.T) {
	t.Run("a group-0 writable ancestor by mode", func(t *testing.T) {
		if os.Geteuid() != 0 || os.Getegid() != 0 {
			t.Skip("needs root for the fixture's group to be group 0")
		}
		parent := filepath.Join(t.TempDir(), "shared")
		root := filepath.Join(parent, "pkg-versions")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(parent, 0o775); err != nil {
			t.Fatal(err)
		}
		ce := wantCustody(t, (Trust{}).CheckCustody(root, true), CustodyWriter, parent)
		wantPrincipal(t, ce, PrincipalOwningGroup, 0)
	})
	t.Run("a group-0 entry in an ancestor's list", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "shared")
		root := filepath.Join(parent, "pkg-versions")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		group0 := buildNFS4ACL(nfs4TypeAllow, nfs4FlagIdentifierGroup, 0, nfs4WriteData, 0)
		defer serveACL(t, parent, xattrNFS4XDR, group0)()
		ce := wantCustody(t, (Trust{}).CheckCustody(root, true), CustodyWriter, parent)
		wantPrincipal(t, ce, PrincipalNamedGroup, 0)
	})
	t.Run("a sticky ancestor group 0 can write holds the walk to its links' owners", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "shared")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, os.ModeSticky|0o755); err != nil {
			t.Fatal(err)
		}
		group0 := buildNFS4ACL(nfs4TypeAllow, nfs4FlagIdentifierGroup, 0, nfs4WriteData, 0)
		defer serveACL(t, dir, xattrNFS4XDR, group0)()
		if !sharedSticky(dir, os.Geteuid(), Trust{}) {
			t.Error("sharedSticky = false for a sticky directory group 0 can write")
		}
	})
}

// ".." moves to the parent of the directory a symlink reached, not of the
// link's own name, so the directory the kernel passes through is judged.
func TestCheckCustody_FollowsDotDotAsTheKernelDoes(t *testing.T) {
	base := mustEval(t, t.TempDir())
	open := filepath.Join(base, "home", "open")
	landing := filepath.Join(open, "deep", "safedir")
	opt := filepath.Join(base, "opt")
	for _, d := range []string{filepath.Join(open, "deep", "dir"), filepath.Join(landing, "tb"), filepath.Join(opt, "safedir", "tb"), filepath.Join(opt, "leaf")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(open, "deep", "dir"), filepath.Join(opt, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a/../safedir", filepath.Join(opt, "link")); err != nil {
		t.Fatal(err)
	}
	t.Run("in a relative path", func(t *testing.T) {
		t.Chdir(opt)
		ce := wantCustody(t, (Trust{}).CheckCustody("a/../safedir", true), CustodyWriter, open)
		if !strings.Contains(ce.Error(), "mode 0777") {
			t.Errorf("error %q does not quote the offending mode", ce)
		}
	})
	for name, path := range map[string]string{
		"in a link target":     filepath.Join(opt, "link", "tb"),
		"in the path as given": opt + "/a/../safedir", // not Join, which cleans ".." away
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := filepath.EvalSymlinks(path); err != nil || !strings.HasPrefix(got, open+"/") {
				t.Fatalf("INVALID: %s resolves to %q, %v; want a path under %s", path, got, err, open)
			}
			wantCustody(t, (Trust{}).CheckCustody(path, true), CustodyWriter, open)
		})
	}
}

// A relative path is walked from "/", not from the working directory.
func TestCheckCustody_JudgesARelativePathFromRoot(t *testing.T) {
	open := filepath.Join(t.TempDir(), "open")
	if err := os.MkdirAll(filepath.Join(open, "work", "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(open, "work"))
	wantCustody(t, (Trust{}).CheckCustody("tools", true), CustodyWriter, open)
}

// A 1777 directory passes as the parent of the tree and is refused as the
// tree itself.
func TestCheckCustody_ExemptsAStickyDirectoryOnlyAsAnAncestor(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	if err := (Trust{}).CheckCustody(dir, false); err != nil {
		t.Errorf("CheckCustody(1777, ancestor) = %v, want nil", err)
	}
	ce := wantCustody(t, (Trust{}).CheckCustody(dir, true), CustodyWriter, dir)
	if !strings.Contains(ce.Error(), "sticky bit stops") {
		t.Errorf("CheckCustody(1777, protected) = %v, want the refusal naming the sticky bit", ce)
	}
}

// A grant to everyone names no identity a list could cover.
func TestCheckCustody_NeverTrustsEveryone(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg-versions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(root, 0o707); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	trust := Trust{UIDs: []int{0, 1, 2, 3000, os.Geteuid()}}
	ce := wantCustody(t, trust.CheckCustody(root, true), CustodyWriter, root)
	wantPrincipal(t, ce, PrincipalEveryone, -1)
}

// An NFSv4 list can grant a named user write the mode does not show, refused
// for a stranger and accepted once declared.
func TestCheckCustody_EvaluatesAnNFSv4ACL(t *testing.T) {
	sample := nfs4Samples["root-owned tools directory, mode 0750"]
	blob, err := base64.StdEncoding.DecodeString(sample.b64)
	if err != nil {
		t.Fatalf("decoding the fixture: %v", err)
	}
	tests := map[string]struct {
		trust   Trust
		wantErr bool
	}{
		"nothing declared":       {trust: Trust{}, wantErr: true},
		"the wrong uid declared": {trust: Trust{UIDs: []int{4242}}, wantErr: true},
		"the writer declared":    {trust: Trust{UIDs: []int{3000}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "pkg-versions")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			defer serveACL(t, root, xattrNFS4XDR, blob)()

			err := tc.trust.CheckCustody(root, true)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("CheckCustody refused a tree whose only extra writer the caller declared: %v", err)
				}
				return
			}
			ce := wantCustody(t, err, CustodyWriter, root)
			wantPrincipal(t, ce, PrincipalNamedUser, 3000)
		})
	}
}

// An attribute this process cannot read refuses; only the answers meaning
// "no extended attributes here" are benign.
func TestCheckCustody_RefusesAnUnreadableACL(t *testing.T) {
	tests := map[string]struct {
		err     error
		wantErr bool
	}{
		"an I/O error":            {err: syscall.EIO, wantErr: true},
		"permission denied":       {err: syscall.EACCES, wantErr: true},
		"a value too big to read": {err: syscall.E2BIG, wantErr: true},
		"no such attribute":       {err: syscall.ENODATA},
		"no extended attributes":  {err: syscall.ENOTSUP},
		// ENOSYS means the call did not happen (a seccomp filter).
		"the call was denied or is unimplemented": {err: syscall.ENOSYS, wantErr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "pkg-versions")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			old := getxattrFn
			getxattrFn = func(string, string, []byte) (int, error) { return 0, tc.err }
			defer func() { getxattrFn = old }()

			err := (Trust{}).CheckCustody(root, true)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("CheckCustody = %v, want nil when getxattr answers %v", err, tc.err)
				}
				return
			}
			wantCustody(t, err, CustodyUnreadable, "")
			if !errors.Is(err, errACLUnreadable) || !errors.Is(err, tc.err) {
				t.Errorf("CheckCustody = %v, want it to wrap errACLUnreadable and %v", err, tc.err)
			}
		})
	}
}

// Bytes that are not a well-formed list refuse rather than parse to an empty
// writer set.
func TestCheckCustody_RefusesAMalformedACL(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg-versions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	defer serveACL(t, root, xattrNFS4XDR, []byte("not an acl"))()

	err := (Trust{}).CheckCustody(root, true)
	wantCustody(t, err, CustodyUnreadable, root)
	if !errors.Is(err, errACLUnreadable) {
		t.Fatalf("CheckCustody = %v, want it to wrap errACLUnreadable", err)
	}
}

// The nfs client's string-principal list is refused, never read as a clean
// tree.
func TestCheckCustody_RefusesTheStringPrincipalDialect(t *testing.T) {
	blob := append(binary.BigEndian.AppendUint32(nil, 0), binary.BigEndian.AppendUint32(nil, 1)...)
	blob = append(blob, []byte("\x00\x00\x00\x00root@example.com")...)
	root := filepath.Join(t.TempDir(), "pkg-versions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	defer serveACL(t, root, xattrNFS4ACL, blob)()

	err := (Trust{}).CheckCustody(root, true)
	wantCustody(t, err, CustodyUnreadable, root)
	if !errors.Is(err, errACLDialectUnsupported) {
		t.Fatalf("CheckCustody = %v, want it to wrap errACLDialectUnsupported", err)
	}
}

// Under POSIX.1e the mask caps every named entry, so rwx for a user under an
// r-x mask grants no write. The fixture is a real list the kernel enforces.
func TestCheckCustody_AcceptsAPOSIXACLThatGrantsNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg-versions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	switch err := setPOSIXACL(root, posixACLNamedUserUnderMask); {
	case err == nil:
	case errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP):
		t.Skipf("this filesystem does not support POSIX ACLs (%v)", err)
	default:
		t.Fatalf("the kernel rejected the fixture ACL (%v); the encoding in encodePOSIXACL is wrong", err)
	}
	if fi, err := os.Lstat(root); err != nil {
		t.Fatalf("lstat: %v", err)
	} else if fi.Mode().Perm()&0o022 != 0 {
		t.Fatalf("the fixture widened the mode to %#o; it is meant to leave it at 0755", fi.Mode().Perm())
	}
	if err := (Trust{}).CheckCustody(root, true); err != nil {
		t.Fatalf("CheckCustody refused a directory whose POSIX ACL grants no write: %v", err)
	}
}

// Another user's folder is called a folder, and what is none keeps the wider word.
func TestCheckComponent_NamesWhatTheOtherUserOwns(t *testing.T) {
	base := t.TempDir()
	dir, file := filepath.Join(base, "tools"), filepath.Join(base, "file")
	mkdirExact(t, dir, 0o700)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		// Root's own files are trusted whoever asks.
		if err := errors.Join(os.Chown(dir, int(strangerUID), -1), os.Chown(file, int(strangerUID), -1)); err != nil {
			t.Fatal(err)
		}
	}
	owner := int(mustStat(t, dir).Uid)
	for path, what := range map[string]string{dir: "the directory at depth", file: "the component at depth"} {
		ce := wantCustody(t, checkComponent(path, owner+1, false, Trust{}), CustodyOwner, path)
		wantPrincipal(t, ce, PrincipalNamedUser, int64(owner))
		if want := fmt.Sprintf("%s %d is owned by uid %d", what, depthOf(path), owner); !strings.Contains(ce.Error(), want) {
			t.Errorf("refusal = %q, want %q in it", ce, want)
		}
	}
}

// An id over 2^31 is negative in an int of 32 bits, which is no reason to call it unknown.
func TestCustodyError_KeepsAVeryLargeID(t *testing.T) {
	t.Parallel()
	const id, wrapped = 4_000_000_000, 4_000_000_000 - 1<<32
	owner := (Trust{}).ownerErr(wrapped, 1, subjectDir, CustodyOwner)
	writer := (Trust{}).writerErr(principal{kind: principalGroup, id: wrapped}, 1, 0o770, subjectDir, CustodyWriter)
	for err, want := range map[error]string{
		owner:  "the directory at depth 1 is owned by uid 4000000000 ",
		writer: "can be modified by gid 4000000000",
	} {
		if ce, ok := errors.AsType[*CustodyError](err); !ok || ce.ID != id || !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %q, want the ID %d and %q in it", err, int64(id), want)
		}
	}
	everyone := (Trust{}).writerErr(principal{kind: principalEveryone}, 1, 0o777, subjectDir, CustodyWriter)
	if ce, ok := errors.AsType[*CustodyError](everyone); !ok || ce.ID != -1 {
		t.Errorf("everyone = %+v, want the ID -1", ce)
	}
}

// The two cheap structural refusals, the ones a typo hits.
func TestCheckCustody_RefusesANonDirectoryAndAMissingPath(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Run("a file in the chain", func(t *testing.T) {
		wantCustody(t, (Trust{}).CheckCustody(filepath.Join(file, "versions"), true), CustodyNotDirectory, file)
	})
	t.Run("the root itself is a file", func(t *testing.T) {
		wantCustody(t, (Trust{}).CheckCustody(file, true), CustodyNotDirectory, file)
	})
	t.Run("a path that does not exist", func(t *testing.T) {
		err := (Trust{}).CheckCustody(filepath.Join(base, "absent", "versions"), true)
		ce := wantCustody(t, err, CustodyExamine, "")
		if want := depthOf(mustEval(t, base)) + 1; ce.Depth != want {
			t.Errorf("Depth = %d, want %d, the missing component's", ce.Depth, want)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("CheckCustody = %v, want it to match fs.ErrNotExist", err)
		}
	})
}

// The walk follows a symlink, so the directory it lands in is judged.
func TestCheckCustody_JudgesTheResolvedChain(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "pkg-versions"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	viaLink := filepath.Join(link, "pkg-versions")
	if err := (Trust{}).CheckCustody(viaLink, true); err != nil {
		t.Fatalf("CheckCustody refused a private tree reached through a symlink: %v", err)
	}
	if err := os.Chmod(real, 0o777); err != nil {
		t.Fatalf("chmod the link target: %v", err)
	}
	wantCustody(t, (Trust{}).CheckCustody(viaLink, true), CustodyWriter, real)
}

// The directory holding a link in the middle of a chain, which
// filepath.EvalSymlinks visits and discards, is judged.
func TestCheckCustody_JudgesTheDirectoryHoldingAnIntermediateSymlink(t *testing.T) {
	base := t.TempDir()
	priv := filepath.Join(base, "priv")
	mid := filepath.Join(base, "mid")
	target := filepath.Join(base, "target")
	for _, dir := range []string{priv, mid, target} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", dir, err)
		}
	}
	link := filepath.Join(mid, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	entry := filepath.Join(priv, "entry")
	if err := os.Symlink(link, entry); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := (Trust{}).CheckCustody(entry, true); err != nil {
		t.Fatalf("CheckCustody refused a private two-hop chain: %v", err)
	}
	if err := os.Chmod(mid, 0o777); err != nil {
		t.Fatalf("chmod the directory holding the middle link: %v", err)
	}
	ce := wantCustody(t, (Trust{}).CheckCustody(entry, true), CustodyWriter, mid)
	if !strings.Contains(ce.Error(), "0777") {
		t.Errorf("error %q does not quote the offending mode", ce)
	}
	wantCustody(t, (Trust{}).CheckCustody(mid, true), CustodyWriter, mid)
}

// A cycle has no resolved path to judge, so it refuses with ELOOP.
func TestCheckCustody_RefusesASymlinkCycle(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	err := (Trust{}).CheckCustody(a, true)
	wantCustody(t, err, CustodyLoop, "")
	if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("error %v does not carry ELOOP", err)
	}
}

// The bound is SYMLOOP_MAX: a chain the kernel resolves, this resolves too.
func TestCheckCustody_FollowsAsManyLinksAsTheKernelWould(t *testing.T) {
	chain := func(t *testing.T, links int) string {
		t.Helper()
		base := t.TempDir()
		target := filepath.Join(base, "installed")
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatalf("Mkdir(%s): %v", target, err)
		}
		next := target
		for i := links - 1; i >= 0; i-- {
			link := filepath.Join(base, fmt.Sprintf("hop%02d", i))
			if err := os.Symlink(next, link); err != nil {
				t.Fatalf("Symlink(%s -> %s): %v", link, next, err)
			}
			next = link
		}
		return next
	}
	t.Run("a chain at the bound resolves", func(t *testing.T) {
		if err := (Trust{}).CheckCustody(chain(t, maxSymlinkHops), true); err != nil {
			t.Errorf("CheckCustody over %d links = %v, want nil", maxSymlinkHops, err)
		}
	})
	t.Run("a chain past the bound is refused", func(t *testing.T) {
		err := (Trust{}).CheckCustody(chain(t, maxSymlinkHops+1), true)
		if !errors.Is(err, syscall.ELOOP) {
			t.Errorf("CheckCustody over %d links = %v, want an ELOOP refusal", maxSymlinkHops+1, err)
		}
	})
}

// sharedSticky reads the list: a 1755 directory an everyone@ entry makes
// writable is shared, so a stranger's symlink in it is refused.
func TestCheckCustody_RefusesAForeignSymlinkInAStickyDirectoryWidenedOnlyByItsACL(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("planting a foreign-owned symlink needs root; sharedSticky's own test is the unprivileged witness")
	}
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "pkg-versions"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(shared, os.ModeSticky|0o755); err != nil {
		t.Fatalf("chmod sticky: %v", err)
	}
	hop := filepath.Join(shared, "hop")
	if err := os.Symlink(real, hop); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := os.Lchown(hop, 12345, 12345); err != nil {
		t.Skipf("cannot chown a symlink here (%v), so the foreign-link case is untested", err)
	}
	everyone := buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoEveryone)
	defer serveACL(t, shared, xattrNFS4XDR, everyone)()

	ce := wantCustody(t, (Trust{}).CheckCustody(filepath.Join(hop, "pkg-versions"), true), CustodyLinkOwner, "")
	wantPrincipal(t, ce, PrincipalNamedUser, 12345)
	if want := depthOf(mustEval(t, shared)) + 1; ce.Depth != want {
		t.Errorf("Depth = %d, want %d, the link's", ce.Depth, want)
	}
}

// mustEval resolves path's symlinks or fails the test.
func mustEval(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", path, err)
	}
	return resolved
}

// serveACL makes the path attribute reader return blob as target's attr, and
// nothing for any other path or name: no ordinary test filesystem can produce
// an NFSv4 list.
func serveACL(t *testing.T, target, attr string, blob []byte) func() {
	t.Helper()
	resolved := mustEval(t, target)
	old := getxattrFn
	getxattrFn = func(path, name string, dest []byte) (int, error) {
		if path != resolved || name != attr {
			return 0, syscall.ENODATA
		}
		if dest == nil {
			return len(blob), nil
		}
		if len(dest) < len(blob) {
			return 0, syscall.ERANGE
		}
		return copy(dest, blob), nil
	}
	return func() { getxattrFn = old }
}

// A directory another principal can write that holds a symlink on the path is
// refused: later operations reach the tree through the name, which that
// principal can repoint.
func TestCheckCustody_RefusesAWritableDirectoryHoldingASymlinkOnThePath(t *testing.T) {
	base := t.TempDir()
	pub := filepath.Join(base, "pub")
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "pkg-versions"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.MkdirAll(pub, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(real, filepath.Join(pub, "tools")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	viaLink := filepath.Join(pub, "tools", "pkg-versions")
	if err := (Trust{}).CheckCustody(viaLink, true); err != nil {
		t.Fatalf("CheckCustody refused a private chain reached through a symlink: %v", err)
	}
	if err := os.Chmod(pub, 0o777); err != nil {
		t.Fatalf("chmod the directory holding the symlink: %v", err)
	}
	wantCustody(t, (Trust{}).CheckCustody(viaLink, true), CustodyWriter, pub)
}

// sharedSticky follows a symlink: a foreign link in a sticky directory reached
// through a private link to it is refused as it is when named directly.
func TestCheckCustody_RefusesAForeignSymlinkReachedThroughAnotherLink(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("planting a foreign-owned symlink needs root")
	}
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "pkg-versions"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil {
		t.Fatalf("chmod sticky: %v", err)
	}
	hop := filepath.Join(shared, "hop")
	if err := os.Symlink(real, hop); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := os.Lchown(hop, 12345, 12345); err != nil {
		t.Skipf("cannot chown a symlink here (%v), so the foreign-link case is untested", err)
	}
	t.Run("named directly", func(t *testing.T) {
		ce := wantCustody(t, (Trust{}).CheckCustody(filepath.Join(hop, "pkg-versions"), true), CustodyLinkOwner, "")
		wantPrincipal(t, ce, PrincipalNamedUser, 12345)
	})
	t.Run("reached through a private link to the sticky directory", func(t *testing.T) {
		via := filepath.Join(base, "via")
		if err := os.Symlink(shared, via); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		wantCustody(t, (Trust{}).CheckCustody(filepath.Join(via, "hop", "pkg-versions"), true), CustodyLinkOwner, "")
	})
}

// sharedSticky decides whether a symlink must be ours, and fails closed.
func TestSharedSticky_AsksTheListAndFailsClosed(t *testing.T) {
	const stranger = 4242
	euid := os.Geteuid()
	newDir := func(t *testing.T, mode os.FileMode) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "d")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		return dir
	}

	t.Run("a private directory", func(t *testing.T) {
		if dir := newDir(t, 0o755); sharedSticky(dir, euid, Trust{}) {
			t.Errorf("sharedSticky(%s) = true on a private directory", dir)
		}
	})
	t.Run("sticky and world-writable by mode", func(t *testing.T) {
		if dir := newDir(t, os.ModeSticky|0o777); !sharedSticky(dir, euid, Trust{}) {
			t.Errorf("sharedSticky(%s) = false on a sticky directory everyone can write", dir)
		}
	})
	t.Run("sticky at 1755, wide only by its access-control list", func(t *testing.T) {
		dir := newDir(t, os.ModeSticky|0o755)
		defer serveACL(t, dir, xattrNFS4XDR, buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, stranger))()
		if !sharedSticky(dir, euid, Trust{}) {
			t.Errorf("sharedSticky(%s) = false although its list lets uid %d write", dir, stranger)
		}
		if sharedSticky(dir, euid, Trust{UIDs: []int{stranger}}) {
			t.Errorf("sharedSticky(%s) = true although the caller declared uid %d", dir, stranger)
		}
	})
	t.Run("sticky at 1755, with a list that grants no write", func(t *testing.T) {
		dir := newDir(t, os.ModeSticky|0o755)
		const readData uint32 = 0x00000001
		defer serveACL(t, dir, xattrNFS4XDR, buildNFS4ACL(nfs4TypeAllow, 0, 0, readData, stranger))()
		if sharedSticky(dir, euid, Trust{}) {
			t.Errorf("sharedSticky(%s) = true although the list grants uid %d nothing but read", dir, stranger)
		}
	})
	t.Run("a list that could not be read", func(t *testing.T) {
		dir := newDir(t, os.ModeSticky|0o755)
		old := getxattrFn
		getxattrFn = func(string, string, []byte) (int, error) { return 0, syscall.EIO }
		defer func() { getxattrFn = old }()
		if !sharedSticky(dir, euid, Trust{}) {
			t.Error("sharedSticky = false for a sticky directory whose list it could not read")
		}
	})
	t.Run("a path it could not stat", func(t *testing.T) {
		dir := newDir(t, 0o755)
		if !sharedSticky(filepath.Join(dir, "does-not-exist"), euid, Trust{}) {
			t.Error("sharedSticky = false for a path it could not stat")
		}
	})
	t.Run("a wide list on a directory that is not sticky", func(t *testing.T) {
		// Without the sticky bit the walk refuses such a component outright.
		dir := newDir(t, 0o755)
		defer serveACL(t, dir, xattrNFS4XDR, buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, stranger))()
		if sharedSticky(dir, euid, Trust{}) {
			t.Errorf("sharedSticky(%s) = true on a directory with no sticky bit", dir)
		}
	})
	t.Run("a regular file", func(t *testing.T) {
		file := filepath.Join(newDir(t, 0o755), "a-file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if sharedSticky(file, euid, Trust{}) {
			t.Error("sharedSticky = true for a regular file")
		}
	})
}

// The runner's own primary gid needs no chown, and no group is trusted.
func TestCheckCustody_RefusesTheProcessOwnGroup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg-versions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(root, 0o775); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	gid := mustStat(t, root).Gid
	ce := wantCustody(t, (Trust{}).CheckCustody(root, true), CustodyWriter, root)
	wantPrincipal(t, ce, PrincipalOwningGroup, int64(gid))
}

func mustStat(t *testing.T, path string) *syscall.Stat_t {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return &st
}

// WRITE_OWNER and WRITE_ACL on a sticky ancestor let a stranger clear the
// sticky bit; every other write grant stays exempt, since the kernel applies
// the sticky rule to each removal and rename whatever the list says.
func TestCheckCustody_RefusesAStickyAncestorWhoseACLGivesItAway(t *testing.T) {
	const stranger = 4242
	tests := map[string]struct {
		mask      uint32
		wantRefus bool
	}{
		"write access, which sticky genuinely contains": {mask: nfs4WriteData},
		"append, likewise": {mask: nfs4AppendData},
		// fs/namei.c may_delete_dentry checks sticky after the directory permission.
		"delete child, which the kernel's sticky rule still overrides": {mask: nfs4DeleteChild},
		"take ownership, which removes the sticky bit":                 {mask: nfs4WriteOwner, wantRefus: true},
		"rewrite the list, which grants the rest":                      {mask: nfs4WriteACL, wantRefus: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "tools")
			root := filepath.Join(parent, "pkg-versions")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			// os.ModeSticky, not octal 0o1000, which Chmod reads as plain 0777.
			if err := os.Chmod(parent, os.ModeSticky|0o777); err != nil {
				t.Fatalf("chmod: %v", err)
			}
			defer serveACL(t, parent, xattrNFS4XDR, buildNFS4ACL(nfs4TypeAllow, 0, 0, tc.mask, stranger))()

			err := (Trust{}).CheckCustody(root, true)
			if !tc.wantRefus {
				if err != nil {
					t.Errorf("CheckCustody = %v, want nil: a plain write grant on a sticky ancestor is what the exemption allows", err)
				}
				return
			}
			ce := wantCustody(t, err, CustodyStickyControl, parent)
			wantPrincipal(t, ce, PrincipalNamedUser, stranger)
		})
	}
}

// The list OpenZFS stores for a chmod 1777 directory carries DELETE_CHILD on
// group@ and everyone@; Linux still enforces sticky over it, so the ancestor
// passes, and every other shared shape built from it is refused.
func TestCheckCustody_AcceptsTheListZFSDerivesForA1777Ancestor(t *testing.T) {
	const stranger = 4242
	zfs1777, err := base64.StdEncoding.DecodeString(nfs4Samples[zfs1777Sample].b64)
	if err != nil {
		t.Fatalf("decoding the fixture: %v", err)
	}
	withWriteACL := slices.Clone(zfs1777)
	binary.BigEndian.PutUint32(withWriteACL[4:], binary.BigEndian.Uint32(withWriteACL[4:])+1)
	withWriteACL = append(withWriteACL, buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteACL, stranger)[nfs4HeaderSize:]...)

	tests := map[string]struct {
		blob       []byte
		onRoot     bool
		parentMode os.FileMode
		rootMode   os.FileMode
		wantKind   CustodyKind
	}{
		"a 1777 ancestor passes": {
			blob: zfs1777, parentMode: os.ModeSticky | 0o777, rootMode: 0o755,
		},
		"a 1777 protected directory is refused": {
			blob: zfs1777, onRoot: true, parentMode: 0o755, rootMode: os.ModeSticky | 0o777, wantKind: CustodyWriter,
		},
		"a 0777 ancestor is refused": {
			blob: zfs1777, parentMode: 0o777, rootMode: 0o755, wantKind: CustodyWriter,
		},
		"a 1777 ancestor whose list also grants WRITE_ACL is refused": {
			blob: withWriteACL, parentMode: os.ModeSticky | 0o777, rootMode: 0o755, wantKind: CustodyStickyControl,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "tools")
			root := filepath.Join(parent, "pkg-versions")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			if err := os.Chmod(root, tc.rootMode); err != nil {
				t.Fatalf("chmod root: %v", err)
			}
			if err := os.Chmod(parent, tc.parentMode); err != nil {
				t.Fatalf("chmod parent: %v", err)
			}
			served := parent
			if tc.onRoot {
				served = root
			}
			defer serveACL(t, served, xattrNFS4XDR, tc.blob)()

			err := (Trust{}).CheckCustody(root, true)
			if tc.wantKind == 0 {
				if err != nil {
					t.Errorf("CheckCustody = %v, want nil: the kernel enforces sticky over DELETE_CHILD", err)
				}
				return
			}
			ce := wantCustody(t, err, tc.wantKind, served)
			if tc.wantKind == CustodyStickyControl {
				wantPrincipal(t, ce, PrincipalNamedUser, stranger)
			}
		})
	}
}

// The ownership rule, asserted directly: no fixture an unprivileged test makes
// belongs to anyone but the runner, who is always allowed.
func TestTrustAllowsOwner_JudgesTheOwningIdentity(t *testing.T) {
	const euid, admin, stranger = 1000, 3000, 4242
	tests := map[string]struct {
		owner int
		trust Trust
		want  bool
	}{
		"this process":                     {owner: euid, want: true},
		"root":                             {owner: 0, want: true},
		"a stranger":                       {owner: stranger, want: false},
		"a stranger the caller declared":   {owner: admin, trust: Trust{UIDs: []int{admin}}, want: true},
		"a stranger beside a declared one": {owner: stranger, trust: Trust{UIDs: []int{admin}}, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.trust.allowsOwner(tc.owner, euid); got != tc.want {
				t.Errorf("allowsOwner(owner=%d, euid=%d) with %+v = %v, want %v", tc.owner, euid, tc.trust, got, tc.want)
			}
		})
	}
}

// The walk judges the path it resolves to: the list the seam serves on the
// resolved directory refuses.
func TestCheckCustody_WalksThroughASymlinkToTheResolvedTree(t *testing.T) {
	const stranger = 4242
	base := t.TempDir()
	real := filepath.Join(base, "elsewhere")
	link := filepath.Join(base, "tools")
	root := filepath.Join(link, "pkg-versions")
	if err := os.MkdirAll(filepath.Join(real, "pkg-versions"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	defer serveACL(t, real, xattrNFS4XDR, buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, stranger))()

	ce := wantCustody(t, (Trust{}).CheckCustody(root, true), CustodyWriter, real)
	wantPrincipal(t, ce, PrincipalNamedUser, stranger)
}

// checkSymlink's unprivileged witness: handing a link to another uid needs
// CAP_CHOWN.
func TestCheckSymlink_JudgesWhoOwnsTheLink(t *testing.T) {
	const euid, admin, stranger = 1000, 3000, 4242
	tests := map[string]struct {
		owner        int
		parentShared bool
		trust        Trust
		wantRefusal  bool
	}{
		"a stranger's link in a sticky directory others can write": {owner: stranger, parentShared: true, wantRefusal: true},
		"the same link where the parent is not shared":             {owner: stranger},
		"our own link, shared parent":                              {owner: euid, parentShared: true},
		"root's link, shared parent":                               {owner: 0, parentShared: true},
		"a declared identity's link, shared parent":                {owner: admin, parentShared: true, trust: Trust{UIDs: []int{admin}}},
		"an undeclared stranger beside a declared one":             {owner: stranger, parentShared: true, trust: Trust{UIDs: []int{admin}}, wantRefusal: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := checkSymlink("/some/link", tc.owner, euid, tc.parentShared, tc.trust)
			if !tc.wantRefusal {
				if err != nil {
					t.Errorf("checkSymlink(owner=%d, shared=%v) = %v, want nil", tc.owner, tc.parentShared, err)
				}
				return
			}
			ce := wantCustody(t, err, CustodyLinkOwner, "")
			wantPrincipal(t, ce, PrincipalNamedUser, stranger)
			if ce.Depth != 2 {
				t.Errorf("Depth = %d, want 2 for /some/link", ce.Depth)
			}
		})
	}
}

// No group, group 0 included, and never everyone is trusted.
func TestTrustAllows_TrustsOnlyUsers(t *testing.T) {
	const euid, admin = 1000, 3000
	trust := Trust{UIDs: []int{admin}}
	for _, p := range []principal{{kind: principalGroup, id: 0}, {kind: principalOwningGroup, id: 0}, {kind: principalGroup, id: euid}, {kind: principalEveryone}} {
		if trust.allows(p, euid) {
			t.Errorf("%v is trusted", p)
		}
	}
	for _, p := range []principal{{kind: principalUser, id: 0}, {kind: principalUser, id: euid}, {kind: principalUser, id: admin}} {
		if !trust.allows(p, euid) {
			t.Errorf("%v is not trusted", p)
		}
	}
}

func TestCheckCustody_ShowsTheTrustHintOnlyWhileItCanHelp(t *testing.T) {
	const hint, stranger = "declare the user as trusted", 4242
	userGrant := buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, stranger)
	everyoneGrant := buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoEveryone)
	tests := map[string]struct {
		blob     []byte
		trust    Trust
		wantHint bool
	}{
		"a user writer, nothing declared":          {blob: userGrant, wantHint: true},
		"a user writer, another user declared":     {blob: userGrant, trust: Trust{UIDs: []int{1234}}},
		"everyone as the writer, nothing declared": {blob: everyoneGrant},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "root")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			defer serveACL(t, dir, xattrNFS4XDR, tc.blob)()
			ce := wantCustody(t, tc.trust.CheckCustody(dir, true), CustodyWriter, dir)
			if got := strings.Contains(ce.Error(), hint); got != tc.wantHint {
				t.Errorf("error %q shows the trust hint = %v, want %v", ce, got, tc.wantHint)
			}
			if strings.Contains(ce.Error(), "Trust.UIDs") {
				t.Errorf("error %q names a Go field", ce)
			}
		})
	}
}

// statAs reports fi with st as its Sys.
type statAs struct {
	os.FileInfo
	st syscall.Stat_t
}

func (o statAs) Sys() any { return &o.st }

// The unprivileged witness that the walk judges a link's owner where sticky
// lets that owner replace it: lstatFn reports the link as a stranger's.
func TestCheckCustody_JudgesTheOwnerOfALinkInASharedDirectory(t *testing.T) {
	const stranger = 4242
	base := mustEval(t, t.TempDir())
	shared := filepath.Join(base, "shared")
	tree := filepath.Join(base, "private", "tools")
	for _, d := range []string{filepath.Join(shared, "sub"), tree} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(shared, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(shared, "link")
	if err := os.Symlink(tree, link); err != nil {
		t.Fatal(err)
	}
	if err := (Trust{}).CheckCustody(link, true); err != nil {
		t.Fatalf("INVALID: CheckCustody through our own link = %v, want nil", err)
	}
	old := lstatFn
	defer func() { lstatFn = old }()
	lstatFn = func(path string) (os.FileInfo, error) {
		fi, err := old(path)
		if err != nil || path != link {
			return fi, err
		}
		st := *fi.Sys().(*syscall.Stat_t)
		st.Uid = stranger
		return statAs{FileInfo: fi, st: st}, nil
	}
	// Through "sub/..", the walk must judge shared again, not keep sub's answer.
	for _, path := range []string{link, shared + "/sub/../link"} {
		ce := wantCustody(t, (Trust{}).CheckCustody(path, true), CustodyLinkOwner, "")
		wantPrincipal(t, ce, PrincipalNamedUser, stranger)
		if want := depthOf(link); ce.Depth != want {
			t.Errorf("CheckCustody(%s) Depth = %d, want %d, the link's", path, ce.Depth, want)
		}
	}
}

// "" is refused, not read as the working directory, which can be private.
func TestCheckCustody_RefusesAnEmptyPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := (Trust{}).CheckCustody(".", true); err != nil {
		t.Fatalf("INVALID: CheckCustody(.) = %v; the working directory must pass, or the guard is not what refuses", err)
	}
	for name, err := range map[string]error{
		"CheckCustody":      (Trust{}).CheckCustody("", true),
		"CheckCustodyEntry": (Trust{}).CheckCustodyEntry(""),
	} {
		if !errors.Is(err, ErrNoCustody) || !errors.Is(err, ErrEmptyPath) {
			t.Errorf("%s(\"\") = %v, want ErrNoCustody and ErrEmptyPath", name, err)
		}
	}
}

// A refusal under a path shaped like a secret renders none of it, at any verb.
func TestCheckCustody_RendersNoPath(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "tok3n-abc123", "state")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, 0o777); err != nil {
		t.Fatal(err)
	}
	refusals := map[string]error{
		"writer":  (Trust{}).CheckCustody(secret, true),
		"missing": (Trust{}).CheckCustody(filepath.Join(secret, "absent"), true),
		"entry":   (Trust{}).CheckCustodyEntry(secret),
	}
	for name, err := range refusals {
		t.Run(name, func(t *testing.T) {
			if err == nil {
				t.Fatal("no refusal")
			}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
				if got := fmt.Sprintf(verb, err); strings.Contains(got, "tok3n-abc123") {
					t.Errorf("%s = %q, want no path", verb, got)
				}
			}
		})
	}
}
