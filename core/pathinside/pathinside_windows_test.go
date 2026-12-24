//go:build windows

package pathinside_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/core/pathinside"
)

// TestDriveRelativeBypassIsClosedOnWindows judges the exported composition on
// the spelling a caller is handed, backslashes and all: a drive-relative path
// fuses its traversal onto the volume, so `C:..\probe` is canonical, and
// [pathinside.HasDotDot] is the half that refuses it. Every row is judged,
// including the two with no traversal: `C:x` must reach the open, while bare
// `C:` is refused because Clean appends a "." after the volume.
func TestDriveRelativeBypassIsClosedOnWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		p           string
		want        bool
		wantRefused bool
	}{
		{"bare drive-relative traversal", `C:..`, true, true},
		{"drive-relative traversal with a child", `C:..\probe`, true, true},
		{"drive-relative traversal on another drive", `D:..\probe`, true, true},
		{"drive-relative buried traversal", `C:a\..\b`, true, true},
		{"UNC share with a traversal", `\\server\share\..`, true, true},
		{"device path with a traversal", `\\?\C:\..`, true, true},
		{"drive-relative plain name", `C:x`, false, false},
		{"drive designator alone", `C:`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pathinside.HasDotDot(tt.p); got != tt.want {
				t.Errorf("HasDotDot(%q) = %v, want %v: the volume designator is %q", tt.p, got, tt.want, filepath.VolumeName(tt.p))
			}
			refused := !pathinside.IsCanonical(tt.p) || pathinside.HasDotDot(tt.p)
			if refused != tt.wantRefused {
				t.Errorf("!IsCanonical(%q) || HasDotDot(%q) = %v, want %v: Clean(%q) = %q", tt.p, tt.p, refused, tt.wantRefused, tt.p, filepath.Clean(tt.p))
			}
		})
	}
}

// TestHygieneRuleAdmitsAFullyQualifiedWindowsPath is the Windows half of the
// guarantee go/envx's Source.SecretFilePath depends on: the hygiene rule takes no
// root and no admission rule, so a fully qualified credential path reaches the
// open. The Linux table cannot exercise one, because fs("/run/secrets/token")
// is `\run\secrets\token`, rooted on the current drive and not absolute.
func TestHygieneRuleAdmitsAFullyQualifiedWindowsPath(t *testing.T) {
	t.Parallel()
	refusedByHygiene := func(p string) bool {
		return !pathinside.IsCanonical(p) || pathinside.HasDotDot(p)
	}
	for _, p := range []string{`C:\run\secrets\token`, `\\host\share\token`, `C:token`} {
		if refusedByHygiene(p) {
			t.Errorf("!IsCanonical(%q) || HasDotDot(%q) = true, want false: a plainly written path must reach the open, Clean(%q) = %q", p, p, p, filepath.Clean(p))
		}
	}
	if p := `C:`; !refusedByHygiene(p) {
		t.Errorf("!IsCanonical(%q) || HasDotDot(%q) = false, want true: Clean(%q) = %q", p, p, p, filepath.Clean(p))
	}
}

// TestAxesOnADriveRelativePath pins the one canonical spelling on which the two
// axes disagree, which is why the canonical-agreement claim in
// [pathinside.IsCanonical] is restricted to a relative name with no volume
// designator and no leading separator. RelEscapes reports false because
// filepath.Clean leaves the volume alone, so the cleaned string begins with
// `D:` rather than with "..".
func TestAxesOnADriveRelativePath(t *testing.T) {
	t.Parallel()
	const p = `D:..\probe`
	if !pathinside.IsCanonical(p) {
		t.Errorf("IsCanonical(%q) = false, want true: Clean(%q) = %q", p, p, filepath.Clean(p))
	}
	if !pathinside.HasDotDot(p) {
		t.Errorf("HasDotDot(%q) = false, want true", p)
	}
	if pathinside.RelEscapes(p) {
		t.Errorf("RelEscapes(%q) = true, want false: Clean(%q) = %q, which does not begin with %q", p, p, filepath.Clean(p), "..")
	}
}

// TestArchiveGuardRefusesNonLocalWindowsNames is the regression for the names
// filepath.IsAbs and a volume-designator test both miss. `\..\leaf` is rooted
// on the current drive, so filepath.Clean clamps its traversal at that root and
// RelEscapes answers false, while filepath.Join("data", name) is `leaf`, a
// sibling of the extraction directory. `report::$DATA` addresses the same file
// as `report`, so an extractor that refuses one must refuse the other.
func TestArchiveGuardRefusesNonLocalWindowsNames(t *testing.T) {
	t.Parallel()
	const dir = "data"
	for _, name := range []string{`\..\leaf`, `\..`, `report::$DATA`, `C:..\leaf`, `C:\leaf`, `NUL`} {
		t.Run(name, func(t *testing.T) {
			if got := archiveGuard(name); got != "not local" {
				t.Errorf("archiveGuard(%q) = %q, want %q: Join(%q, name) = %q", name, got, "not local", dir, filepath.Join(dir, name))
			}
		})
	}
	if joined := filepath.Join(dir, `\..\leaf`); joined != "leaf" {
		t.Errorf("Join(%q, %q) = %q, want %q: the guard's reason for refusing the name no longer holds", dir, `\..\leaf`, joined, "leaf")
	}
	if name := `..\leaf`; archiveGuard(name) != "escapes" {
		t.Errorf("archiveGuard(%q) = %q, want %q: an ordinary relative traversal keeps its own error", name, archiveGuard(name), "escapes")
	}
}

// TestContainsOnWindowsVolumeRoots pins which volume roots name a directory and
// which name an object. A complete UNC share is one directory with two
// spellings, and [pathinside.Root.Contains] terminates the bare one before
// filepath.Rel, whose comparison loop cannot advance once both operands end; a
// regression there shows up as a test binary timeout naming Contains rather than
// as a failed assertion. Every other volume root is compared by its spelling
// alone, because it is not a directory: Windows opens `\\.\C:` as the volume and
// `\\.\C:\` as that volume's root directory, a volume GUID path the same way,
// and a UNC name missing its host or its share names no directory at all. Both
// argument orders are listed, because the two sides reach different code.
func TestContainsOnWindowsVolumeRoots(t *testing.T) {
	t.Parallel()
	const guid = `\\?\Volume{b75e2c83-0000-0000-0000-602f00000000}`
	tests := []struct {
		root   string
		target string
		want   bool
	}{
		// A complete UNC share: one directory, two spellings.
		{`\\host\share`, `\\host\share\`, true},
		{`\\host\share\`, `\\host\share`, true},
		{`\\host\share`, `\\host\share`, true},
		{`\\host\share`, `\\host\share\x`, true},
		{`\\host\share\`, `\\host\share\x`, true},
		{`\\host\share`, `\\host\share-evil\x`, false},
		{`\\host\share`, `\\host\second\x`, false},
		// An extended UNC share is the same directory behind a device prefix.
		{`\\?\UNC\host\share`, `\\?\UNC\host\share\`, true},
		{`\\?\UNC\host\share\`, `\\?\UNC\host\share`, true},
		{`\\?\UNC\host\share`, `\\?\UNC\host\share\x`, true},
		{`\\?\UNC\host\share`, `\\?\UNC\host\second\x`, false},
		// An extended share whose share name is empty names no directory at
		// any depth: filepath reads `\\?\UNC\s\` as the whole volume of
		// `\\?\UNC\s\\x`, so the name below it is a name inside a designator
		// rather than a child.
		{`\\?\UNC\s\\x`, `\\?\UNC\s\\x\y`, false},
		{`\\?\UNC\s\\x`, `\\?\UNC\s\\x`, true},
		// A UNC designator whose host is empty is not a device path, however
		// much its third byte looks like one: a prefix is matched at its exact
		// position only. `\\??\` is the same case one byte over, host "??" and
		// an empty share. `\\\..\` is one filepath refuses for its "..",
		// leaving an introducer and no designator.
		{`///./`, `///./x`, false},
		{`///./`, `///./`, true},
		{`//??//x`, `//??//x/y`, false},
		{`//??//x`, `//??//x`, true},
		{`///../x`, `///../x/y`, false},
		{`///../x`, `///../x`, true},
		// An extended UNC share whose host field is a single ".": a host read
		// from behind the prefix is a field, never a device marker.
		{`\\?\UNC\.\share`, `\\?\UNC\.\share\`, true},
		{`\\?\UNC\.\share\`, `\\?\UNC\.\share`, true},
		{`\\?\UNC\.\share`, `\\?\UNC\.\share\x`, true},
		// A storage device: the bare spelling is the object, the terminated
		// spelling is its root directory, and filepath.Join cannot even use the
		// bare one as a base (Join(`\\?\C:`, "leaf") is `\\?\C:leaf`).
		{`\\.\C:`, `\\.\C:`, true},
		{`\\.\C:\`, `\\.\C:`, false},
		{`\\.\C:`, `\\.\C:\`, false},
		{`\\.\C:`, `\\.\C:\x`, false},
		{`\\.\C:\`, `\\.\C:\x`, true},
		{`\\?\C:`, `\\?\C:`, true},
		{`\\?\C:\`, `\\?\C:`, false},
		{`\\?\C:`, `\\?\C:\`, false},
		{`\\?\C:`, `\\?\C:\x`, false},
		{`\\?\C:\`, `\\?\C:\x`, true},
		// A volume GUID path makes the same distinction.
		{guid, guid, true},
		{guid, guid + `\`, false},
		{guid + `\`, guid, false},
		{guid + `\`, guid + `\x`, true},
		// A UNC name missing its host or its share names no directory, so it
		// contains its own spelling and nothing else.
		{`\\server`, `\\server`, true},
		{`\\server`, `\\server\`, false},
		{`\\server\`, `\\server`, false},
		{`\\server\`, `\\server\`, true},
		{`\\server\`, `\\server\x`, false},
		{`\\s\\`, `\\s\`, false},
		{`\\s\`, `\\s\\`, false},
		{`\\s\`, `\\s\\x`, false},
		{`\\?`, `\\?\`, false},
		{`\\.`, `\\.\`, false},
		// A drive letter keeps filepath.Rel's own answer, because it names that
		// drive's current directory. filepath reads a designator as a drive
		// letter whenever the second byte is a colon, whatever precedes it, so
		// `\:` is drive-relative too and not a volume root.
		{`C:`, `C:\`, false},
		{`\:`, `\:?`, true},
		{`\:`, `\:`, true},
		// Cleaning can GIVE a path a volume and make it rooted: `\.\:\x` cleans
		// to `\:\x`, whose second byte is a colon. The written test refuses it.
		{`\:\x`, `\.\:\x`, false},
		{`\.\:\x`, `\:\x`, false},
		{`C:\`, `C:`, false},
		{`C:\a`, `C:\a\b`, true},
		{`C:\a`, `C:\a-evil`, false},
	}
	for _, tt := range tests {
		t.Run(tt.root+" vs "+tt.target, func(t *testing.T) {
			if got := pathinside.Root(tt.root).Contains(tt.target); got != tt.want {
				t.Errorf("Root(%q).Contains(%q) = %v, want %v", tt.root, tt.target, got, tt.want)
			}
		})
	}
}

// TestContainsFoldsCaseOnAVolumeObject pins the one comparison a volume object
// still takes part in: Windows compares path components without regard to case
// and accepts either separator, so the same object written differently is the
// same object. This is the rule filepath.Rel applies with strings.EqualFold,
// carried into the branch that never reaches Rel.
func TestContainsFoldsCaseOnAVolumeObject(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		root   string
		target string
		want   bool
	}{
		{`\\SERVER`, `\\server`, true},
		{`//server`, `\\server`, true},
		{`\\.\c:`, `\\.\C:`, true},
		{`\\server`, `\\server2`, false},
	} {
		if got := pathinside.Root(tt.root).Contains(tt.target); got != tt.want {
			t.Errorf("Root(%q).Contains(%q) = %v, want %v", tt.root, tt.target, got, tt.want)
		}
	}
}

// TestStrictlyBelowExcludesTheRootOnWindows is where the recipe's lexical
// alternative fails: Windows gives one directory several names, so comparing
// the cleaned spellings of root and target accepts the root itself. `Data` and
// `data` are one directory that Clean spells two ways, and so are the two
// spellings of a complete UNC share. Containment in both directions is what
// refuses them.
func TestStrictlyBelowExcludesTheRootOnWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		root   string
		target string
		want   bool
	}{
		{`Data`, `data`, false},
		{`data`, `Data`, false},
		{`\\host\share`, `\\host\share\`, false},
		{`\\host\share\`, `\\host\share`, false},
		{`\\host\share`, `\\host\share\x`, true},
		{`Data`, `data\x`, true},
		{`C:\srv\data`, `C:\srv\DATA`, false},
		{`C:\srv\data`, `C:\srv\data\2026`, true},
	}
	for _, tt := range tests {
		t.Run(tt.root+" vs "+tt.target, func(t *testing.T) {
			if got := strictlyBelow(pathinside.Root(tt.root), tt.target); got != tt.want {
				t.Errorf("strictlyBelow(Root(%q), %q) = %v, want %v", tt.root, tt.target, got, tt.want)
			}
			if tt.want {
				return
			}
			if filepath.Clean(tt.target) == filepath.Clean(tt.root) {
				t.Errorf("Clean(%q) == Clean(%q): this row no longer shows why the recipe cannot compare cleaned spellings", tt.target, tt.root)
			}
		})
	}
}

// TestStrictDescentIsLexicalOnWindows is why docs/non-goals.md calls the recipe
// LEXICAL strict descent. Win32 normalization trims a trailing period, so
// `dir\...` opens dir itself
// (https://learn.microsoft.com/en-us/dotnet/standard/io/file-path-formats#trim-characters),
// while the recipe reports a strict descendant. os.SameFile is the
// operation-time check a caller that must spare the root needs; this test
// creates a directory, stats it twice and changes nothing.
func TestStrictDescentIsLexicalOnWindows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	alias := filepath.Join(dir, "...")
	if !strictlyBelow(pathinside.Root(dir), alias) {
		t.Errorf("strictlyBelow(Root(%q), %q) = false, want true: the recipe answers on names alone", dir, alias)
	}
	root, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat(%q): %v", dir, err)
	}
	aliased, err := os.Stat(alias)
	if err != nil {
		t.Fatalf("Stat(%q): %v", alias, err)
	}
	if !os.SameFile(root, aliased) {
		t.Errorf("os.SameFile(Stat(%q), Stat(%q)) = false, want true: the alias no longer names the root, so the recipe's gap is gone", dir, alias)
	}
}

// TestIsLocalNameOnWindows pins the names [pathinside.IsLocalName] refuses that
// filepath.IsAbs and a volume-designator test both miss. `\..\leaf` is rooted on
// the current drive, so filepath.Clean clamps its traversal and
// filepath.Join("data", name) is `leaf`, a sibling of the extraction directory.
// `report::$DATA` addresses the same file as `report`, and `NUL` is a device
// rather than a file.
func TestIsLocalNameOnWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		p    string
		want bool
	}{
		{`docs\readme.md`, true},
		{`..extras\movie.mkv`, true},
		{`\..\leaf`, false},
		{`\..`, false},
		{`\leaf`, false},
		{`C:..\leaf`, false},
		{`C:\leaf`, false},
		{`report::$DATA`, false},
		{`NUL`, false},
		{`COM1`, false},
		{`\\host\share\x`, false},
	}
	for _, tt := range tests {
		t.Run(tt.p, func(t *testing.T) {
			if got := pathinside.IsLocalName(tt.p); got != tt.want {
				t.Errorf("IsLocalName(%q) = %v, want %v: Join(%q, name) = %q", tt.p, got, tt.want, "data", filepath.Join("data", tt.p))
			}
		})
	}
	if joined := filepath.Join("data", `\..\leaf`); joined != "leaf" {
		t.Errorf("Join(%q, %q) = %q, want %q: the reason for refusing the name no longer holds", "data", `\..\leaf`, joined, "leaf")
	}
}
