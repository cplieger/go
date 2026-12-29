package pathinside_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cplieger/go/core/pathinside"
)

// fuzzPaths is the adversarial seed corpus shared by the targets below: roots
// and targets that differ only in a name extension (the prefix-sibling case),
// traversals of every depth, names that merely begin with two dots, unclean
// spellings, absolute/relative mixes, the filesystem root, and the degenerate
// empty and dot forms. The committed seeds are the durable fuzz coverage — the
// weekly coverage-guided run starts from these every time.
var fuzzPaths = []string{
	"",
	".",
	"..",
	"/",
	"//",
	"/a/b",
	"/a/b/",
	"/a/b/c",
	"/a/b-evil",
	"/a/b-evil/c",
	"/a/bevil",
	"/a/b/..extras",
	"/a/b/..extras/movie.mkv",
	"/a/b/../../etc/passwd",
	"/a/x/../b",
	"/a/b/./c",
	"a/b",
	"a/b/c",
	"a/../b",
	"a/../..",
	"../a/b",
	"../../etc",
	"..extras",
	"...",
	".hidden",
	`..\evil`,
	"/a/b/\x00c",
	"/a/b/ c ",
	// The three rune pairs Unicode 17 newly case-folds (Go 1.27); Unicode 15
	// held each member distinct. They are ordinary names on Unix, where
	// filepath.Rel compares components byte-exactly, and fold-equal on Windows,
	// where it compares them with strings.EqualFold — so these are the inputs on
	// which the Rel-derived oracle below and a hand-rolled byte comparison would
	// disagree, which is exactly the regression the oracle exists to catch.
	// TestCaseIsThePlatformsRule states the contract they pin.
	"/a/\uFB05",
	"/a/\uFB06",
	"/a/\u0390",
	"/a/\u1FD3",
	// Volume designators: a drive-relative traversal (the shape that fuses ".."
	// onto the volume), its plain-name control, a buried traversal, a UNC share
	// and a device path. On Unix each is one ordinary file name.
	`C:..`,
	`C:x`,
	`C:..\x`,
	`C:a\..\b`,
	`\\server\share\..`,
	`\\?\C:\..`,
	// The Windows volume roots whose class decides whether they name a
	// directory at all: a complete share in both spellings, an extended share,
	// a storage device in both spellings, a UNC name with no share, and one
	// with an empty share. TestContainsOnWindowsVolumeRoots pins the answer for
	// each pair; here they are the inputs that reach the branch filepath.Rel
	// cannot be asked about.
	`\\host\share`,
	`\\host\share\`,
	`\\host\share\x`,
	`\\?\UNC\host\share`,
	`\\?\UNC\host\share\`,
	`\\?\UNC\s\\x`,
	`\\.\C:`,
	`\\.\C:\`,
	`\\?\C:`,
	`\\?\C:\`,
	`\\server`,
	`\\server\`,
	`\\s\`,
	`\\s\\`,
	`///./`,
	// Incomplete UNC designators, by two routes: `\\??\` is an ordinary
	// designator whose HOST is "??", a prefix being matched at its exact
	// position only, and `\\\..\` is one filepath refuses for its "..".
	`//??//x`,
	`//??//x/y`,
	`///../x`,
	`///../x/y`,
	// An extended UNC share whose host field is a single ".": a host read from
	// behind the prefix is a field, never a device marker.
	`\\?\UNC\.\share`,
	`\\?\UNC\.\share\`,
	// A colon after the volume designator: filepath.Join adds no separator
	// after a base that ends in one, so `logs:` cannot be reconstructed from.
	`logs:`,
	`logs:\x`,
	// A designator filepath reads as a drive letter, whatever byte precedes
	// the colon: drive-relative, not a volume root, though it begins with a
	// separator. `\.\:\x` is where cleaning CHANGES absoluteness: `\:\x` has a
	// two-byte volume and a rooted suffix.
	`\:`,
	`\:?`,
	`\:\x`,
	`\.\:\x`,
	// Device spellings filepath.Clean has no fixed point on, and the colon name
	// whose second cleaning moves the first component.
	`\??\C:`,
	`\??\.`,
	`.\abc:\..\..`,
	// Plan 9 reads a leading "#" as a device prefix, which filepath.IsAbs
	// reports as absolute there and as an ordinary relative name everywhere
	// else. "./#c/time" and "a/../#c/time" pass filepath.IsLocal there and
	// clean to that absolute device path; "#c/.." cleans to ".".
	"#c/time",
	"./#c/time",
	"a/../#c/time",
	"#c/..",
	"#e/x",
	"/a/#c/time",
}

// FuzzInsideMatchesRelOracle drives Root.Contains with arbitrary path pairs and
// checks it against an independently-derived filepath.Rel oracle: the target is
// inside the root exactly when Rel succeeds and the FIRST SEGMENT of its result
// is not "..". The oracle splits the relative path into segments rather than
// testing a string prefix, so it is not a restatement of the implementation — a
// regression to the naive strings.HasPrefix(rel, "..") form disagrees with it on
// every name that merely begins with two dots ("..extras"), and a regression to
// a strings.HasPrefix(target, root) containment test disagrees on every
// prefix sibling ("/a/b-evil" under "/a/b").
//
// Every path reported inside additionally has to survive reconstruction: its
// relative form must be non-escaping, and joining it back onto the root must
// reproduce the cleaned target in its directory spelling. That is the property
// callers actually rely on — a path reported inside can be re-derived as root
// plus a downward path, so it cannot reach outside when it is joined.
// Reconstruction is compared the way the platform compares path components,
// which folds case on Windows (see samePath), and it is asked only of a pair
// whose byte spellings filepath.Join can rebuild (see reconstructibleOracle).
//
// The relative form is NOT required to be relative in isolation. On Plan 9 the
// suffix of an absolute pair can be a device path that filepath.IsAbs reports
// as absolute on its own ("/a" against "/a/#c/time" yields "#c/time"), and that
// pair is genuinely contained.
//
// The target is purely lexical, so it touches no filesystem: nothing here builds
// a real path out of fuzz input.
func FuzzInsideMatchesRelOracle(f *testing.F) {
	for _, root := range fuzzPaths {
		for _, target := range fuzzPaths {
			f.Add(root, target)
		}
	}
	f.Add("/a", "/a/#c/time")               // absolute pair whose relative suffix is a Plan 9 device path
	f.Add(".", "./#c/time")                 // cleaning makes the target absolute on Plan 9
	f.Add("#c/..", "#e/x")                  // cleaning makes the root relative on Plan 9
	f.Add(`\\host\share`, `\\host\share\`)  // the pair raw filepath.Rel does not return for
	f.Add(`\\host\share\`, `\\host\share`)  // the same pair in the order Rel refuses
	f.Add(`\\host\share`, `\\host\share`)   // a bare share against itself: Rel's "." breaks reconstruction
	f.Add(`\\.\C:\`, `\\.\C:`)              // a volume's root directory against the volume object
	f.Add(`\\server`, `\\server\x`)         // an incomplete UNC base filepath.Join underspecifies
	f.Add(`\\s\\`, `\\s\`)                  // a UNC name whose share is empty
	f.Add(`\\s\`, `\\s\\x`)                 // the same name with a child below it
	f.Add(`\:`, `\:?`)                      // a drive-letter designator that begins with a separator
	f.Add("./#c", "#c/x")                   // a root whose cleaned form is the device path the target is under
	f.Add("///./", "///./x")                // a UNC designator whose host is empty, not a device prefix
	f.Add(`\\?\UNC\s\\x`, `\\?\UNC\s\\x\y`) // an extended share whose share name is empty, with a name below it
	f.Add("logs:", `logs:\x`)               // a colon after the volume: Join("logs:", "x") is `logs:x`
	f.Add(".", "logs:")                     // a colon-bearing TARGET: Clean leaves it, Join(".", target) prefixes `.\`
	f.Add("#c/..", "#e/..")                 // two different devices that both clean to the current directory
	f.Add("#c", "#e/../#c")                 // a device name below a different device
	f.Add("#c", "#c/../x")                  // a traversal clamped at the device root
	f.Add(`\\?\UNC\.\share`, `\\?\UNC\.\share\`)
	f.Add(`\\?\UNC\.\share\`, `\\?\UNC\.\share`) // an extended share whose host field is "." , both orders
	f.Add(`//??//x`, `//??//x/y`)                // an incomplete UNC name whose host spells a device prefix
	f.Add(`///../x`, `///../x/y`)                // an introducer whose designator filepath refuses
	f.Add(`\:\x`, `\.\:\x`)                      // cleaning gives the target a volume and makes it rooted
	f.Fuzz(func(t *testing.T, root, target string) {
		if root == "" {
			// The empty root is the one deliberate divergence from the
			// filepath.Rel oracle: Root("") fails closed and contains nothing,
			// where Rel would clean "" to "." (see the Root doc). Pinned by
			// TestRootZeroValue; the oracle governs every non-empty root.
			if pathinside.Root(root).Contains(target) {
				t.Fatalf(`Root("").Contains(%q) = true, want false: the empty root must contain nothing`, target)
			}
			return
		}
		got := pathinside.Root(root).Contains(target)

		if namesNoDirectoryOracle(root) || namesNoDirectoryOracle(target) {
			// A Windows volume object is not a directory, and filepath.Rel
			// cannot be asked about one: its comparison loop does not advance
			// for a bare share against the terminated spelling, and it errors
			// in the reverse order. Such a name stands for itself alone.
			if want := samePath(filepath.FromSlash(root), filepath.FromSlash(target)); got != want {
				t.Fatalf("Root(%q).Contains(%q) = %v, want %v: a volume object contains its own spelling and nothing else", root, target, got, want)
			}
			return
		}
		root, target = directorySpellingOracle(root), directorySpellingOracle(target)

		// Two different device selectors are never comparable, and cleaning
		// destroys the selector: "#c/.." and "#e/.." both clean to ".".
		rootDevice, rootNames := deviceSelectorOracle(root)
		targetDevice, targetNames := deviceSelectorOracle(target)
		if rootDevice != targetDevice {
			if got {
				t.Fatalf("Root(%q).Contains(%q) = true, but the pair is written under different device selectors (%q and %q)", root, target, rootDevice, targetDevice)
			}
			return
		}
		if rootDevice != "" {
			root, target = string(filepath.Separator)+rootNames, string(filepath.Separator)+targetNames
		}

		// Three refusals in this order, each ruling out a different pair, as the
		// Root.Contains doc describes. The oracle carries them rather than
		// leaving them to filepath.Rel's error, because Rel does not report
		// every such pair as an error: on Plan 9 "#c/time" is absolute by
		// filepath.IsAbs while Rel's own test looks for a leading separator.
		if filepath.IsAbs(root) != filepath.IsAbs(target) {
			// Cleaning can carry a path across the boundary: on Windows
			// `\.\:\x` has no volume as written and cleans to `\:\x`, which has
			// one and is rooted.
			if got {
				t.Fatalf("Root(%q).Contains(%q) = true, but one of the pair is written absolute and the other is not", root, target)
			}
			return
		}
		if filepath.IsAbs(filepath.Clean(root)) != filepath.IsAbs(filepath.Clean(target)) {
			// The cleaned spellings are the ones Rel compares: "#c/.." cleans
			// to the relative "." and "./#c/time" to the absolute "#c/time".
			if got {
				t.Fatalf("Root(%q).Contains(%q) = true, but one of the pair is absolute after cleaning and the other is not", root, target)
			}
			return
		}

		rel, err := filepath.Rel(root, target)
		if err != nil {
			if got {
				t.Fatalf("Root(%q).Contains(%q) = true, but the pair is not lexically comparable: %v", root, target, err)
			}
			return
		}

		// Reading the first SEGMENT keeps the oracle independent of the
		// implementation's prefix test: strings.HasPrefix(rel, "..") disagrees
		// with it on "..extras". The segment is taken from the CLEANED result:
		// filepath.Rel documents a call to Clean on its result, but its
		// descendant fast path returns a substring of the cleaned TARGET
		// (Go 1.27.4 path/filepath/path.go, the closing `return targ[t0:]`), so
		// Clean's `.\` prefix for a first component holding a colon survives
		// there and "." against `.\abc:\..\..` returns `.\..`.
		first, _, _ := strings.Cut(filepath.Clean(rel), string(filepath.Separator))
		if want := first != ".."; got != want {
			t.Fatalf("Root(%q).Contains(%q) = %v, oracle (first segment of cleaned rel %q) = %v", root, target, got, rel, want)
		}
		if !got {
			return
		}
		if pathinside.RelEscapes(rel) {
			t.Fatalf("Root(%q).Contains(%q) = true but RelEscapes(%q) = true", root, target, rel)
		}
		if !reconstructibleOracle(root) || !reconstructibleOracle(target) {
			// A colon below the volume breaks Join's rebuilding on either side,
			// as a base and as a target.
			return
		}
		if joined, want := filepath.Join(root, rel), filepath.Clean(target); !samePath(joined, want) {
			t.Fatalf("Root(%q).Contains(%q) = true but Join(root, %q) = %q, want %q", root, target, rel, joined, want)
		}
	})
}

// samePath compares two spellings of one path the way the platform compares
// path components: filepath.Rel folds case on Windows, so a reconstructed name
// can differ from the cleaned target by case alone there (the fold-equal rune
// pairs in fuzzPaths are the inputs that show it), and byte-exactly elsewhere.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// namesNoDirectoryOracle reports whether p is a Windows volume root that names
// no directory: a UNC name missing its host or its share, the bare spelling of
// a storage device, or an introducer whose designator filepath refused. The
// answers are Windows's, pinned by TestContainsOnWindowsVolumeRoots; the
// component comparison below is derived independently.
func namesNoDirectoryOracle(p string) bool {
	prefix, names, ok := volumeFieldsOracle(filepath.VolumeName(p))
	if !ok {
		return uncIntroducerOracle(p)
	}
	if share := extendedShareNamesOracle(prefix, names); share != nil {
		// An extended share is read at every depth, so `\\?\UNC\s\`, the whole
		// volume of `\\?\UNC\s\\x`, names no directory however many names are
		// written below it.
		names = share
	} else if prefix != "" {
		return bareVolumeRootOracle(p)
	}
	return len(names) != 2 || names[0] == "" || names[1] == ""
}

// uncIntroducerOracle reports whether p is written with the two leading
// separators Windows reads as a UNC introducer while filepath answers no
// designator, which happens for one holding an exact ".." (Go 1.27.4
// internal/filepathlite/path_windows.go, validVolumeNameLen). Off Windows they
// are ordinary bytes, which runtime.GOOS answers here.
func uncIntroducerOracle(p string) bool {
	return runtime.GOOS == "windows" && len(p) >= 2 && os.IsPathSeparator(p[0]) && os.IsPathSeparator(p[1])
}

// extendedShareNamesOracle returns the host and share of an extended UNC
// designator, or nil for any other. The prefix arrives separately, so no host
// text can stand in for it.
func extendedShareNamesOracle(prefix string, names []string) []string {
	if prefix != "" && len(names) >= 2 && strings.EqualFold(names[0], "UNC") {
		return names[1:]
	}
	return nil
}

// reconstructibleOracle reports whether filepath.Join can rebuild p's own
// spelling from a relative name. A colon below the volume designator breaks it
// two ways on Windows: Join adds no separator after a base ending in a colon,
// so Join("logs:", "x") is `logs:x`; and dropping an introduced "." component
// makes Clean allocate, after which postClean prepends `.\`, so Join(".",
// "logs:") is `.\logs:` while Clean("logs:") is `logs:` (Go 1.27.4
// path/filepath/path_windows.go join, internal/filepathlite/path.go Clean,
// path_windows.go postClean).
func reconstructibleOracle(p string) bool {
	return runtime.GOOS != "windows" || !strings.Contains(p[len(filepath.VolumeName(p)):], ":")
}

// deviceSelectorOracle returns the Plan 9 device selector p is written under
// and the names below it, the selector being the whole first component. The one
// platform fact is filepath.IsAbs's reading of a leading "#" (Go 1.27.4
// internal/filepathlite/path_plan9.go); the split is a byte scan, not
// strings.Cut.
func deviceSelectorOracle(p string) (device, names string) {
	if !strings.HasPrefix(p, "#") || !filepath.IsAbs("#") {
		return "", p
	}
	for i := range len(p) {
		if os.IsPathSeparator(p[i]) {
			return p[:i], p[i+1:]
		}
	}
	return p, ""
}

// directorySpellingOracle rewrites the bare spelling of a complete UNC share as
// its root directory, the one volume root that names a directory. filepath.Rel
// compares the cleaned strings before it strips their volumes, so the two
// spellings have to arrive as one.
func directorySpellingOracle(p string) string {
	if !bareVolumeRootOracle(p) || !completeShareOracle(filepath.VolumeName(p)) {
		return p
	}
	return filepath.VolumeName(p) + string(filepath.Separator)
}

// bareVolumeRootOracle reports whether p's cleaned form holds nothing below a
// volume designator that is a volume root rather than a drive letter.
func bareVolumeRootOracle(p string) bool {
	vol := filepath.VolumeName(p)
	_, _, ok := volumeFieldsOracle(vol)
	return ok && filepath.Clean(p) == filepath.Clean(vol)
}

// completeShareOracle reports whether vol carries both a host and a share.
// Behind an extended prefix the two fields decide alone, because a host read
// from there is a field, never a device marker: the host of `\\?\UNC\.\share`
// is ".", and filepath still reads a complete share (Go 1.27.4
// internal/filepathlite/path_windows.go, volumeNameLen's UNC arm). The prefix
// test applies to a designator's own first name, where it keeps `\\.\C:` from
// reading as a share.
func completeShareOracle(vol string) bool {
	prefix, names, ok := volumeFieldsOracle(vol)
	if !ok {
		return false
	}
	if share := extendedShareNamesOracle(prefix, names); share != nil {
		return len(share) == 2 && share[0] != "" && share[1] != ""
	}
	return prefix == "" && len(names) == 2 && names[0] != "" && names[1] != ""
}

// volumeFieldsOracle splits a volume designator into the names its grammar
// holds, returning the device prefix SEPARATELY so that no host text can be
// read as one: a prefix is matched against the first three bytes and needs a
// separator after them, so `\\??\` is an ordinary designator whose host is
// "??". The empty name a missing host or share leaves behind is kept. ok is
// false for no designator and for a drive letter (Go 1.27.4
// internal/filepathlite/path_windows.go, volumeNameLen and pathHasPrefixFold).
func volumeFieldsOracle(vol string) (prefix string, names []string, ok bool) {
	if vol == "" || (len(vol) >= 2 && vol[1] == ':') {
		return "", nil, false
	}
	if device, below, found := cutDevicePrefixOracle(vol); found {
		if below == "" {
			return device, nil, true
		}
		return device, splitAtSeparatorsOracle(below), true
	}
	if len(vol) < 2 || !os.IsPathSeparator(vol[0]) || !os.IsPathSeparator(vol[1]) {
		return "", nil, false
	}
	return "", splitAtSeparatorsOracle(vol[2:]), true
}

// cutDevicePrefixOracle reports the device prefix vol begins with and the names
// written below it. filepath matches `\\.`, `\\?` and `\??` against the first
// three bytes only, requires a separator after them and takes the component
// following that separator as part of the volume, which is what keeps a UNC
// designator with an empty host (`\\\.`) from reading as a device path (Go
// 1.27.4 internal/filepathlite/path_windows.go, volumeNameLen's device case and
// pathHasPrefixFold).
func cutDevicePrefixOracle(vol string) (prefix, below string, ok bool) {
	switch {
	case len(vol) < 3:
		return "", "", false
	case os.IsPathSeparator(vol[0]) && os.IsPathSeparator(vol[1]) && (vol[2] == '.' || vol[2] == '?'):
		prefix = string(vol[2])
	case os.IsPathSeparator(vol[0]) && vol[1] == '?' && vol[2] == '?':
		prefix = "??"
	default:
		return "", "", false
	}
	switch {
	case len(vol) == 3:
		return prefix, "", true
	case !os.IsPathSeparator(vol[3]):
		return "", "", false
	}
	return prefix, vol[4:], true
}

// splitAtSeparatorsOracle splits s at every byte os.IsPathSeparator accepts,
// keeping every empty name it produces.
func splitAtSeparatorsOracle(s string) []string {
	var names []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || os.IsPathSeparator(s[i]) {
			names = append(names, s[start:i])
			start = i + 1
		}
	}
	return names
}

// FuzzInsideRejectsPrefixSibling pins the security invariant the separator
// buys, over arbitrary inputs: EXTENDING a root's final name segment never
// produces a path inside that root. Whatever the root is and whatever is
// appended to it, as long as the appended text starts no new segment, the
// result is a sibling — "/srv/data" + "-evil" is not inside "/srv/data" — which
// is precisely the case a strings.HasPrefix containment test accepts.
//
// Roots with no final segment to extend are skipped, because appending to them
// creates a CHILD rather than a sibling: appending "evil" to "/" is "/evil" and
// to "." is ".evil", both genuinely inside. A volume root is skipped for the
// same reason: appending to `\\host\share` writes a different share name, and
// appending to `\\.\C:` a different device. An extension the platform reads as
// the SAME name is skipped too: on Windows filepath.Rel compares with
// strings.EqualFold, so the root "\xef", one invalid byte that decodes as
// U+FFFD, and the extended "\xef\xbf\xbd", the encoding of that same rune,
// are one name there and containment correctly reports self-equality.
func FuzzInsideRejectsPrefixSibling(f *testing.F) {
	for _, root := range fuzzPaths {
		for _, suffix := range []string{"-evil", "evil", ".", "..", "\x00", " ", "-", "..extras"} {
			f.Add(root, suffix)
		}
	}
	f.Add("\xef", "\xbf\xbd") // an extension that completes the root's invalid byte into the same rune
	f.Fuzz(func(t *testing.T, root, suffix string) {
		root = filepath.Clean(root)
		if root == "." || isFilesystemRoot(root) {
			return // no final segment to extend
		}
		if bareVolumeRootOracle(root) || namesNoDirectoryOracle(root) {
			return // the appended text lands inside the volume designator
		}
		if suffix == "" || strings.ContainsAny(suffix, `/\`) {
			return // an appended separator starts a new segment: that is a child, not a sibling
		}
		if samePath(root, root+suffix) {
			return // the extension produced a spelling of the root itself, not a sibling
		}
		if pathinside.Root(root).Contains(root + suffix) {
			t.Fatalf("Root(%q).Contains(%q) = true: extending the root's own name must not be inside it", root, root+suffix)
		}
	})
}

// FuzzRelEscapesGovernsJoin pins the safety direction between the two
// containment predicates: a JUDGEABLE name RelEscapes accepts always lands
// INSIDE the root it is joined onto. That is the contract a caller leans on
// when it validates a name first and joins it afterwards.
//
// The converse is deliberately NOT asserted, because it is false —
// TestNameValidationIsStricterThanContainment pins the counterexample ("../a"
// under root "a"): the two predicates answer different questions, one about
// the shape of a NAME, one about the location of a RESULT.
//
// The accepted direction is restricted to the names the package ADMITS,
// [pathinside.IsLocalName], which is the same rule the README's archive guard
// applies: a name that is absolute, rooted on the current Windows drive,
// carries a volume designator, is empty, names a Windows device, carries a
// colon or turns absolute once cleaned is not admitted, and joining one onto a
// relative root can move ABOVE that root (see the RelEscapes doc for the
// Clean/Join asymmetry this exploits: Join("data", `\..\leaf`) is "leaf").
func FuzzRelEscapesGovernsJoin(f *testing.F) {
	for _, root := range fuzzPaths {
		for _, rel := range fuzzPaths {
			f.Add(root, rel)
		}
	}
	f.Add("data", "/..")           // absolute name whose traversal is clamped by Clean, then re-attached by Join
	f.Add("data", "/../x")         // the same shape with a name after the traversal
	f.Add("data", `\..\leaf`)      // the Windows spelling of that shape: rooted on the current drive, no volume
	f.Add("a", "../a")             // leaves the root and returns to it: refused by name, inside by result
	f.Add("a", "../a/b")           // the same shape, landing on a descendant
	f.Add("data", `.\abc:\..\..`)  // Windows colon name: a second Clean moves the first component
	f.Add(".", "./#c/time")        // Plan 9 device path a single Clean uncovers
	f.Add(".", "a/../#c/time")     // the same, reached through a traversal
	f.Add("logs:", "x")            // a base ending in a colon: Join adds no separator after it
	f.Add("data", "report::$DATA") // a Windows alternate data stream, which IsLocalName refuses
	f.Add("./#c", "time")          // a base whose own starting point cleaning moves, on Plan 9
	f.Fuzz(func(t *testing.T, root, rel string) {
		escapes := pathinside.RelEscapes(rel)

		// RelEscapes is the first component of the name cleaned ONCE. Asserting
		// idempotence instead is wrong on Windows: a removed component can
		// leave a colon in filepath.Clean's buffer, postClean then prepends
		// `.\`, and `.\abc:\..\..` cleans to `.\..` and then to "..".
		once := filepath.Clean(rel)
		firstComponent, _, _ := strings.Cut(once, string(filepath.Separator))
		if want := firstComponent == ".."; escapes != want {
			t.Fatalf("RelEscapes(%q) = %v, but the first component of Clean(%q) = %q is %q", rel, escapes, rel, once, firstComponent)
		}

		if escapes || !pathinside.IsLocalName(rel) {
			return
		}
		if !isJudgeableBase(root) || !reconstructibleOracle(root) {
			// Root("") contains nothing by contract (TestRootZeroValue owns
			// it), a root the package does not judge carries no containment
			// statement for the name joined onto it, and a base filepath.Join
			// does not read as a directory cannot be joined onto at all.
			return
		}
		joined := filepath.Join(root, rel)
		if filepath.IsAbs(joined) != filepath.IsAbs(filepath.Clean(root)) {
			t.Fatalf("RelEscapes(%q) = false and the name is admissible, but Join(%q, name) = %q changed absoluteness: the joined name no longer reads under that root", rel, root, joined)
		}
		if !pathinside.Root(root).Contains(joined) {
			t.Fatalf("RelEscapes(%q) = false but Join(%q, rel) = %q is not inside the root", rel, root, joined)
		}
	})
}

// isJudgeableBase reports whether root is a path Root.Contains can judge a
// joined name against: it names a directory, its absoluteness survives
// cleaning and one filepath.Clean leaves it unchanged, which are the premise
// and two of the three clauses IsLocalName's godoc states
// (reconstructibleOracle above is the third). On Plan 9 "./#c/time" cleans to
// the absolute "#c/time", so a name joined onto it is no longer comparable to
// it; on Windows `.\abc:\..\..` cleans to `.\..` and then to "..", two
// different directories.
func isJudgeableBase(root string) bool {
	if root == "" || namesNoDirectoryOracle(root) {
		return false
	}
	cleaned := filepath.Clean(root)
	return filepath.IsAbs(root) == filepath.IsAbs(cleaned) && filepath.Clean(cleaned) == cleaned
}

// isFilesystemRoot reports whether p is its own parent — "/" on Unix, a volume
// root on Windows. Such a path both has no final segment to extend and clamps
// every traversal, so the two fuzz targets above exclude it from the invariants
// those properties break.
func isFilesystemRoot(p string) bool {
	return filepath.Dir(p) == p
}

// FuzzHasDotDotSurvivesCleaning pins the invariant that makes HasDotDot safe to
// pair with normalization: if a path was NOT written with a ".." component,
// cleaning it cannot produce one, because filepath.Clean only drops and merges
// components, never invents them. The unit tables prove the converse — that a
// traversal cleaning would REMOVE is still reported.
//
// That implication is asked only of an input whose volume length survives
// cleaning. Where it does not, `\??\.` has its whole spelling read as a volume,
// so HasDotDot sees no component at all, while Clean appends a period and
// filepath's volume parser then refuses `\??\..`
// because a volume may not contain an exact ".." (Go 1.27.4
// internal/filepathlite/path_windows.go, validVolumeNameLen), exposing the
// parent to the walker.
//
// Each input is also checked against an INDEPENDENT component oracle: a manual
// byte scan on os.IsPathSeparator rather than strings.SplitSeq(filepath.ToSlash(p),
// "/"). The two agree on both platforms, so this is a genuine second opinion:
// it fails on strings.Contains(p, "..") (wrong on "key..v2"), a split on both
// separator characters (wrong on a Unix filename containing a backslash), and
// a version that cleaned p first (the fusion this package exists to prevent).
//
// Seeds include the axis-disagreement rows from TestAxesDisagreeOnUncleanInput,
// the inputs a fusion regression would break first.
//
// Purely lexical: nothing here builds a real path out of fuzz input.
func FuzzHasDotDotSurvivesCleaning(f *testing.F) {
	for _, p := range fuzzPaths {
		f.Add(p)
	}
	f.Add("/run/secrets/../../etc/shadow") // axis disagreement: RelEscapes false, HasDotDot true
	f.Add("/dumps/../etc")                 // axis disagreement, backup-destination shape
	f.Add("a/../b")                        // axis disagreement, relative shape
	f.Add("/dumps/nightly/..")             // traversal as the last component
	f.Add("key..v2")                       // two adjacent dots inside a name
	f.Add("/dumps/a..b")                   // the same, as a path component
	f.Add("a//..//b")                      // doubled separators around a traversal
	f.Add("./../dumps")                    // a dot component beside a traversal
	f.Add(`a\..\b`)                        // one component on Unix, three on Windows
	f.Add(`C:..`)                          // drive-relative traversal fused onto the volume
	f.Add(`C:..\x`)                        // the same shape with a name after the traversal
	f.Add(`\??\C:`)                        // device spelling filepath.Clean is not idempotent on
	f.Add(`\??\.`)                         // cleaning turns the volume into a parent component
	f.Fuzz(func(t *testing.T, p string) {
		got := pathinside.HasDotDot(p)

		if want := hasDotDotOracle(p); got != want {
			t.Fatalf("HasDotDot(%q) = %v, independent component oracle = %v", p, got, want)
		}

		cleaned := filepath.Clean(p)
		if !got && len(filepath.VolumeName(cleaned)) == len(filepath.VolumeName(p)) {
			if hasDotDotOracle(cleaned) {
				t.Fatalf("HasDotDot(%q) = false but Clean(%q) = %q holds a %q component: cleaning must not introduce traversal that was not written", p, p, cleaned, "..")
			}
			if pathinside.HasDotDot(cleaned) {
				t.Fatalf("HasDotDot(%q) = false but HasDotDot(Clean(%q) = %q) = true", p, p, cleaned)
			}
		}
		// Canonicality is identity against filepath.Clean and nothing more.
		// Cleaning twice is not the same as cleaning once on every Windows
		// device spelling: bare `\??\C:` cleans to `\??\C:.`, and again to
		// `\??\C:..`, so a cleaned path is not canonical by definition.
		if want := p == filepath.Clean(p); pathinside.IsCanonical(p) != want {
			t.Fatalf("IsCanonical(%q) = %v, want %v: Clean(%q) = %q", p, pathinside.IsCanonical(p), want, p, cleaned)
		}
	})
}

// hasDotDotOracle reports whether p holds a ".." component after its volume
// designator, derived independently of the implementation: a manual scan that
// ends a component at every byte os.IsPathSeparator accepts, rather than a
// split of filepath.ToSlash(p) on "/". os.IsPathSeparator accepts "\" only on
// Windows, so the oracle carries the same platform rule by a different route.
// The volume skip is the one step it shares with the implementation, because
// only filepath owns the Windows volume grammar; the component scan is not
// shared.
func hasDotDotOracle(p string) bool {
	p = p[len(filepath.VolumeName(p)):]
	start := 0
	for i := 0; i <= len(p); i++ {
		if i == len(p) || os.IsPathSeparator(p[i]) {
			if p[start:i] == ".." {
				return true
			}
			start = i + 1
		}
	}
	return false
}
