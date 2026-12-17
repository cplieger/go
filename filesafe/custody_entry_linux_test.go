package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// An entry owned by another identity can be rewritten by its owner whatever
// its mode says. The asking identity is a parameter, so the rule is pinned at
// any privilege.
func TestCheckCustodyEntry_RefusesAnEntryOwnedByAnotherIdentity(t *testing.T) {
	const stranger = 4242
	path := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(path, []byte("x"), 0o700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if os.Geteuid() == 0 {
		// Root's own files are trusted whoever asks.
		if err := os.Chown(path, stranger, -1); err != nil {
			t.Fatalf("chown the fixture to uid %d: %v", stranger, err)
		}
	}
	owner := int(mustStat(t, path).Uid)
	if owner == 0 {
		t.Fatal("the fixture is owned by root, which is trusted whoever asks, so this test would prove nothing")
	}
	other := owner + 1

	if err := (Trust{}).checkCustodyEntry(path, owner); err != nil {
		t.Fatalf("checkCustodyEntry refused an entry owned by the identity running the check: %v", err)
	}
	ce := wantCustody(t, (Trust{}).checkCustodyEntry(path, other), CustodyOwner, "")
	wantPrincipal(t, ce, PrincipalNamedUser, int64(owner))
	if ce.Depth != 0 || !strings.Contains(ce.Error(), "the entry is owned by uid") || !strings.Contains(ce.Error(), "declare the user as trusted") {
		t.Errorf("refusal = %q at depth %d, want the entry's owner named at depth 0 with the trust hint", ce, ce.Depth)
	}
	if err := (Trust{UIDs: []int{owner}}).checkCustodyEntry(path, other); err != nil {
		t.Errorf("checkCustodyEntry refused uid %d after the caller declared it: %v", owner, err)
	}
}

// A list that could not be evaluated is not proof there is nothing to find,
// and it must not be reported as a writer either.
func TestCheckCustodyEntry_FailsClosedWhenTheListCannotBeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(path, []byte("x"), 0o700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := (Trust{}).CheckCustodyEntry(path); err != nil {
		t.Fatalf("CheckCustodyEntry refused a private fixture: %v", err)
	}
	old := getxattrFn
	getxattrFn = func(string, string, []byte) (int, error) { return 0, syscall.EIO }
	defer func() { getxattrFn = old }()

	err := (Trust{}).CheckCustodyEntry(path)
	ce := wantCustody(t, err, CustodyUnreadable, "")
	if !errors.Is(err, errACLUnreadable) || !errors.Is(err, syscall.EIO) {
		t.Errorf("CheckCustodyEntry = %v, want it to wrap errACLUnreadable and EIO", err)
	}
	if ce.Principal != 0 || strings.Contains(ce.Error(), "writable") {
		t.Errorf("refusal = %q naming %v: nobody was found writable", ce, ce.Principal)
	}
}

// A symlink's 0777 grants nothing and chmod follows it, so it is refused as a
// symlink rather than by mode.
func TestCheckCustodyEntry_RefusesASymlinkAsASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "artifact")
	if err := os.WriteFile(target, []byte("x"), 0o700); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	ce := wantCustody(t, (Trust{}).CheckCustodyEntry(link), CustodySymlinkEntry, "")
	if strings.Contains(ce.Error(), "writable") || ce.Principal != 0 {
		t.Errorf("refusal = %q naming %v: a link's mode is not a grant", ce, ce.Principal)
	}
}

// A missing entry is examined, not judged.
func TestCheckCustodyEntry_RefusesAMissingEntry(t *testing.T) {
	err := (Trust{}).CheckCustodyEntry(filepath.Join(t.TempDir(), "absent"))
	wantCustody(t, err, CustodyExamine, "")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CheckCustodyEntry = %v, want it to match fs.ErrNotExist", err)
	}
}

// The trust hint shows for a user writer while none is declared, and never
// for a group or everyone, and names no Go field.
func TestCheckCustodyEntry_NamesTheTrustKnobOnlyWhileItCanHelp(t *testing.T) {
	const knob, stranger = "declare the user as trusted", 4242
	userGrant := buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, stranger)
	everyoneGrant := buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoEveryone)
	tests := map[string]struct {
		blob     []byte
		mode     os.FileMode
		trust    Trust
		class    PrincipalClass
		wantHint bool
	}{
		"a user writer, nothing declared":      {blob: userGrant, mode: 0o700, class: PrincipalNamedUser, wantHint: true},
		"a user writer, another user declared": {blob: userGrant, mode: 0o700, trust: Trust{UIDs: []int{1234}}, class: PrincipalNamedUser},
		"everyone as the writer":               {blob: everyoneGrant, mode: 0o700, class: PrincipalEveryone},
		"the group as the writer":              {mode: 0o720, class: PrincipalOwningGroup},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "artifact")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			if tc.blob != nil {
				defer serveACL(t, path, xattrNFS4XDR, tc.blob)()
			}
			ce := wantCustody(t, tc.trust.CheckCustodyEntry(path), CustodyWriter, "")
			if ce.Principal != tc.class || !strings.Contains(ce.Error(), "the entry is writable by ") {
				t.Errorf("refusal = %q naming %v, want a writer refusal naming %v", ce, ce.Principal, tc.class)
			}
			if got := strings.Contains(ce.Error(), knob); got != tc.wantHint {
				t.Errorf("refusal %q names %s = %v, want %v", ce, knob, got, tc.wantHint)
			}
			if strings.Contains(ce.Error(), "Trust.UIDs") {
				t.Errorf("refusal %q names a Go field", ce)
			}
		})
	}
}
