package pathinside

import (
	"os"
	"path/filepath"
	"strings"
)

// Root is the tree a containment question is asked against — the sticky side
// of the comparison. Construct it ONCE, where the confinement boundary is
// decided, and let targets flow past it: a Root held in a named field or
// variable has no pair left to transpose, unlike an inline
// pathinside.Root(x).Contains(y), where x and y can be swapped and still
// compile. (A site whose root varies per item while the target is fixed is the
// inverted case — keep the inline form there.)
//
// A Root is constructed by plain conversion: pathinside.Root("/srv/data"). The
// conversion IS the construction — no constructor, no validation, no hidden
// state. Nothing is normalized at conversion time either: cleaning happens
// inside filepath.Rel at judgment time, so Root("/a/b/"), Root("/a/./b") and
// Root("/a/b") judge every target identically — though not at identical cost: a
// root whose spelling forces filepath.Clean to rewrite it (a "." component)
// pays for that rewrite on every target it judges, for as long as the value
// lives. On Unix a clean or trailing-separator root judges a clean or
// trailing-separator CONTAINED target for zero allocations, which is the set
// pathinside_bench_test.go measures; a target whose own spelling forces that
// rewrite (a "." component, a doubled separator) allocates, and so does an
// outside target wherever filepath.Rel builds the parent path it returns. A
// root that is a bare complete UNC share (`\\host\share`) also builds its
// root-directory spelling on every target. Store a filepath.Clean'd root when
// the value comes from configuration and will judge many paths, PROVIDED
// cleaning leaves filepath.IsAbs unchanged AND a second cleaning leaves the
// result unchanged: on Plan 9 cleaning "./#c" to "#c" moves the root from the
// current directory into the kernel device tree, and on Windows `\??\C:`
// cleans to `\??\C:.` and then to `\??\C:..`, each a different starting point
// and a different answer.
//
// The zero value Root("") CONTAINS NOTHING: every Contains answer is false. An
// empty root is almost always an unset field or a missed configuration value,
// and the fail-open alternative — filepath.Rel cleans "" to ".", silently
// confining to the current working directory, a boundary nobody chose — is the
// direction a containment bug must not take. A caller that genuinely wants
// cwd-relative containment writes Root(".") and says so.
type Root string

// Contains reports whether target names the root itself or a path beneath it.
// It is the containment predicate a caller reaches for before letting an
// externally-influenced path reach the filesystem: an archive entry name, a
// filesystem-event path, a request-supplied file path, a path read back out of
// a log the program itself wrote.
//
// The root and the target are both cleaned by filepath.Rel, so "/a/b/",
// "/a/./b" and "/a/x/../b" are all the same root, and nothing else is
// normalized beyond the bare volume root spelling below: no symlink
// resolution, no Unicode normalization, no conversion between absolute and
// relative.
//
// CASE IS THE PLATFORM'S RULE, and it is the one place this method is not
// byte-exact: filepath.Rel compares path components case-INSENSITIVELY on
// Windows and byte-exactly on Unix and Plan 9, so Root("/srv/Data").Contains(
// "/srv/data/x") is false on Linux and true on Windows. This package neither
// adds that folding nor removes it. A newer Go's fold table can only make
// containment MORE permissive on Windows, never less (docs/contract.md lists
// the pairs a recent release added). The
// hygiene predicates ([RelEscapes], [HasDotDot], [IsCanonical]) are immune:
// they compare against the literal "..", which has no case-fold partners.
//
// THE ROOT ITSELF IS CONTAINED. Root(p).Contains(p) is true for every
// non-empty p: the tree rooted at root includes root itself (a scan that
// starts at root, a watch registered on root, an archive's "./" entry). A
// caller that must EXCLUDE the root (an operation that would rewrite or delete
// the tree's own directory when handed an empty relative name) needs a second,
// explicit test of its own — a false from this method never means "not equal
// to root".
//
// The comparison is LEXICAL: it says nothing about what the two paths resolve
// to. A symlink at root/link pointing at /etc makes root/link/passwd lexically
// inside root, and this method reports it as such — the right answer for a
// NAME-level decision (is this name mine to handle), the wrong one for an
// ACCESS-level decision (may this open succeed). A caller that opens, reads,
// writes, renames or removes through the path needs os.Root (os.OpenRoot,
// os.OpenInRoot), which closes most of the TOCTOU window this predicate cannot
// see, within the limits it documents: on Plan 9 and GOOS=js it holds a
// directory name rather than a handle, and on GOOS=js symlink validation has a
// race of its own. Use both when both questions apply.
//
// Two paths that cannot be compared lexically are refused rather than guessed:
// an absolute target against a relative root (or the reverse), and on Windows
// two different volumes. Absoluteness is tested here rather than left to
// filepath.Rel, which reports most of those pairs as an error but not all of
// them: on Plan 9 a device path ("#c/time") is absolute by filepath.IsAbs while
// Rel's own test looks for a leading separator, so it answers with the device
// path itself as the relative result.
//
// TWO DIFFERENT PLAN 9 DEVICES ARE NEVER COMPARED. The written device selector
// is cut off each operand and compared first, because cleaning destroys it:
// "#c/.." and "#e/.." both clean to "." and filepath.Rel then answers ".", so
// Root("#c/..").Contains("#e/..") is false here. An operand written with no
// selector has none, so a root read from the current directory never contains a
// target read from a device: Root("./#c").Contains("#c/x") is false. Below one
// selector the remaining names are compared as a rooted path, which clamps a
// ".." at the device root the way the kernel does, so
// Root("#c").Contains("#c/../x") is true.
//
// Both the WRITTEN and the CLEANED spellings are tested, because cleaning can
// carry a path across the absolute boundary and each test rules out a
// different pair. The written test is what refuses a pair cleaning moves onto
// one side: on Windows `\.\:\x` carries no volume as written and cleans to
// `\:\x`, whose second byte is a colon, which gives it a two-byte volume and a
// rooted suffix, so Root(`\:\x`).Contains(`\.\:\x`) is false. The cleaned test
// is the one Rel itself compares: on Plan 9 "#c/.." cleans to the relative "."
// and "./#c/time" to the absolute "#c/time", so Root(".").Contains("./#c/time")
// is false. On Plan 9 the device comparison above refuses the device pairs
// before either test sees them. A pair written on one side of the boundary and
// cleaned on it too is compared normally, which is why "/a/#c/time" is inside
// "/a".
//
// A WINDOWS VOLUME OBJECT IS NOT A DIRECTORY, so the two carry separate names
// here. The bare and separator-terminated spellings of a complete UNC share,
// `\\host\share` and `\\host\share\`, name one directory and are judged as one
// root, extended UNC shares (`\\?\UNC\host\share`) with them. Every other
// volume root is compared by its spelling alone and contains nothing but
// itself: a storage-device or namespace name (`\\.\C:`, `\\?\Volume{...}`),
// because Windows opens the bare spelling as the object and the terminated
// spelling as that object's root directory, and a UNC name missing its host or
// its share (`\\server`), because it names no directory at all. A drive letter
// keeps filepath.Rel's own answer, because `C:` names that drive's current
// directory.
//
// Containment is promised for a pair compared on one side of the absolute
// boundary: two relative names read under the same starting directory, or two
// absolute paths on one volume, which covers an ordinary slash-rooted path on
// any platform and, on Windows, a drive letter or a complete UNC share. Every
// other spelling still gets the answer stated above, but it is an answer about
// names rather than about directories.
func (r Root) Contains(target string) bool {
	if r == "" {
		return false
	}
	root := string(r)
	rootKind, targetKind := volumeRootKind(root), volumeRootKind(target)
	if rootKind == volumeObject || targetKind == volumeObject {
		return sameSpelling(root, target)
	}
	if rootKind == volumeShareRoot {
		root = shareRootDirectory(root)
	}
	if targetKind == volumeShareRoot {
		target = shareRootDirectory(target)
	}
	rootDevice, rootNames := cutDeviceSelector(root)
	targetDevice, targetNames := cutDeviceSelector(target)
	if rootDevice != targetDevice {
		return false
	}
	if rootDevice != "" {
		// Below one device the names are a rooted path, which is what clamps a
		// ".." at the device root instead of walking out of the device.
		root, target = string(filepath.Separator)+rootNames, string(filepath.Separator)+targetNames
	}
	if filepath.IsAbs(root) != filepath.IsAbs(target) {
		return false
	}
	if filepath.IsAbs(filepath.Clean(root)) != filepath.IsAbs(filepath.Clean(target)) {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return !RelEscapes(rel)
}

// volumeKind is what a path's volume designator names, which on Windows decides
// whether filepath.Rel can be asked about the path at all.
type volumeKind int

const (
	// volumeNone is a path filepath.Rel compares as written: one carrying no
	// volume designator, a drive-letter path, or a path with names below its
	// volume root.
	volumeNone volumeKind = iota
	// volumeShareRoot is the bare spelling of a complete UNC share
	// (`\\host\share`, `\\?\UNC\host\share`): the same directory as the
	// separator-terminated spelling, the only form filepath.Rel can compare.
	volumeShareRoot
	// volumeObject names something that is not a directory: a UNC name missing
	// its host or its share (`\\server`), which names no directory at all, or
	// the bare spelling of a storage device or namespace (`\\.\C:`,
	// `\\?\Volume{...}`), whose root directory is the terminated spelling.
	volumeObject
)

// volumeRootKind classifies p by its volume designator, reading the one
// platform-dependent fact from filepath itself: a volume designator exists
// only on Windows, so every path is volumeNone elsewhere.
func volumeRootKind(p string) volumeKind {
	return volumeRootKindAt(p, filepath.VolumeName(uncProbe) != "")
}

// uncProbe is a complete UNC share, the shape filepath answers a designator for
// on Windows and "" on every other platform.
const uncProbe = `\\host\share`

// volumeRootKindAt classifies p, taking as a parameter whether this platform
// reads two leading separators as a UNC introducer, which is what makes the
// Windows rule testable where there are no volumes.
//
// A written introducer whose designator filepath REFUSES is a volume object:
// filepath answers "" for a designator holding an exact ".." component
// (Go 1.27.4 internal/filepathlite/path_windows.go, validVolumeNameLen), so
// `\\\..\x` has an introducer, no designator, and names no directory.
func volumeRootKindAt(p string, uncIntroducer bool) volumeKind {
	vol := filepath.VolumeName(p)
	prefix, names, ok := volumeFields(vol)
	switch {
	case !ok:
		if uncIntroducer && len(p) >= 2 && os.IsPathSeparator(p[0]) && os.IsPathSeparator(p[1]) {
			return volumeObject
		}
		return volumeNone
	case prefix != "" && len(names) >= 2 && strings.EqualFold(names[0], "UNC"):
		names = names[1:]
	case prefix != "":
		if filepath.Clean(p) == filepath.Clean(vol) {
			return volumeObject
		}
		return volumeNone
	}
	if len(names) != 2 || names[0] == "" || names[1] == "" {
		return volumeObject
	}
	if filepath.Clean(p) == filepath.Clean(vol) {
		return volumeShareRoot
	}
	return volumeNone
}

// volumeFields splits a volume designator into the names its grammar holds,
// returning the device prefix SEPARATELY so that no host text can be read as
// one: `\\??\` is an ordinary UNC designator whose host happens to be "??",
// because filepath matches a prefix at its exact position only. names holds the
// names written below a device prefix, or the host and the share of a UNC
// designator, keeping the empty name a missing host or share leaves behind so
// that `\\server`, `\\s\` and `\\\.` can be told apart. ok is false when there
// is nothing to split: no designator, or a drive-letter designator, which
// filepath reports for any path whose second byte is a colon (Go 1.27.4
// internal/filepathlite/path_windows.go, volumeNameLen's first case) and which
// filepath.Rel compares as written. filepath.ToSlash rewrites the separator
// Windows accepts in either spelling, and does so only on Windows, the only
// platform filepath.VolumeName returns a designator on.
func volumeFields(vol string) (prefix string, names []string, ok bool) {
	if len(vol) >= 2 && vol[1] == ':' {
		return "", nil, false
	}
	slashed := filepath.ToSlash(vol)
	if device, below, found := devicePrefix(slashed); found {
		if below == "" {
			return device, nil, true
		}
		return device, strings.Split(below, "/"), true
	}
	if !strings.HasPrefix(slashed, "//") {
		return "", nil, false
	}
	return "", strings.Split(slashed[2:], "/"), true
}

// cutDeviceSelector cuts off the Plan 9 device selector p is written under and
// returns the names below it, reading the platform's own answer to whether a
// leading "#" selects a device: filepath.IsAbs reports it absolute on Plan 9
// and nowhere else (Go 1.27.4 internal/filepathlite/path_plan9.go, IsAbs), so
// the whole arm is inert off Plan 9.
func cutDeviceSelector(p string) (device, names string) {
	return cutDeviceSelectorAt(p, strings.HasPrefix(p, "#") && filepath.IsAbs(p))
}

// cutDeviceSelectorAt takes the platform fact as a parameter, so a table on any
// platform can drive the Plan 9 rule. The selector is the WHOLE first
// component, attach specification included, because that is what names the
// device a later ".." is clamped against.
func cutDeviceSelectorAt(p string, deviceRooted bool) (device, names string) {
	if !deviceRooted {
		return "", p
	}
	device, names, _ = strings.Cut(p, string(filepath.Separator))
	return device, names
}

// devicePrefix reports the device prefix a slash-written volume designator
// begins with, and the names written below it. The prefix is read at its EXACT
// position, which is what keeps a missing UNC host (`\\\.`, whose host is empty
// and whose share is ".") from reading as one: filepath matches `\\.`, `\\?`
// and `\??` against the first three bytes and requires a separator after them,
// then takes the component following that separator as part of the volume
// (Go 1.27.4 internal/filepathlite/path_windows.go, volumeNameLen's device case
// and pathHasPrefixFold).
func devicePrefix(slashed string) (prefix, below string, ok bool) {
	if len(slashed) < 3 {
		return "", "", false
	}
	switch slashed[:3] {
	case "//.":
		prefix = "."
	case "//?":
		prefix = "?"
	case "/??":
		prefix = "??"
	default:
		return "", "", false
	}
	switch {
	case len(slashed) == 3:
		return prefix, "", true
	case slashed[3] != '/':
		return "", "", false
	}
	return prefix, slashed[4:], true
}

// shareRootDirectory spells a bare complete UNC share as its root directory, so
// that both spellings reach filepath.Rel as one root: Rel compares the cleaned
// strings before it strips their volumes, and its comparison loop cannot advance
// once both end (Go 1.27.4 path/filepath/path.go, the
// `base = string(Separator)` branch). Terminating such a volume leaves the
// volume itself unchanged, which is what makes the two spellings one directory.
func shareRootDirectory(p string) string {
	return filepath.VolumeName(p) + string(filepath.Separator)
}

// sameSpelling reports whether two paths are one name written twice, by the
// platform's own rules: Windows accepts either separator and compares path
// components without regard to case, the comparison filepath.Rel makes with
// strings.EqualFold.
func sameSpelling(a, b string) bool {
	return strings.EqualFold(filepath.FromSlash(a), filepath.FromSlash(b))
}

// RelEscapes reports whether rel, read as a path relative to some root, leaves
// that root: it IS ".." or it begins with ".." followed by a separator.
//
// It is a separate function from [Root.Contains], not folded into it: fusing
// them would force every caller to buy both. Root.Contains asks whether one
// path lies within another; RelEscapes asks whether a relative NAME is
// well-formed for use under a root — asked BEFORE joining the name onto
// anything (an archive entry name, a configured sub-path), or by a caller
// already holding a filepath.Rel result (an os.Root-relative Stat or Remove)
// that should not pay for a second Rel. It takes the relative name alone, so
// there is no pair to swap and no [Root] to construct.
//
// rel is cleaned first, so an uncleaned traversal buried mid-string
// ("a/../../etc") is still caught. This is also the boundary between this
// package's two axes: a traversal that NORMALIZES AWAY is not an escape —
// "/run/secrets/../../etc/shadow" cleans to "/etc/shadow" and reports false
// here. A caller asking instead whether a path was WRITTEN with traversal in
// it — a config-supplied credential path, a backup destination — wants
// [HasDotDot]; reaching for RelEscapes there turns a deliberate refusal into
// an acceptance.
//
// RelEscapes is deliberately STRICTER than [Root.Contains]'s locational
// answer: a name that walks out of the root and back into a directory sharing
// the root's name ("../a" under root "a") is refused here while the joined
// result — the root itself — is inside. A caller validating an untrusted name
// wants this strictness; a caller classifying a path it was already handed
// wants Root.Contains. Fusing them would silently pick one answer for both.
//
// The test is separator-precise: a leading-".." STRING prefix test would
// refuse the legitimate name "..extras/movie.mkv". Requiring the separator
// (or an exact "..") splits the cases: "../x" escapes, "..extras/x" does not.
//
// RelEscapes is absoluteness-agnostic, and it answers for every string:
// "/etc/passwd" cleans to itself, is not "..", and does not begin with "../",
// so it reports false. It judges the traversal in a name and nothing else, so a
// caller validating an untrusted name pairs it with [IsLocalName], which owns
// the refusal of a name that cannot be used under a root at all. Ask RelEscapes
// FIRST where the two refusals carry different messages, because it is what
// gives a traversal its own diagnostic.
func RelEscapes(rel string) bool {
	rel = filepath.Clean(rel)
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// IsLocalName reports whether name is admissible as an untrusted RELATIVE
// NAME. It judges the NAME and takes no base, and it is the one call to make
// before an archive entry name, a configured sub-path or any other name from
// outside is joined onto a directory; it fails closed, so a name it refuses is
// never admitted.
//
// What admission buys depends on the BASE, which is the caller's half:
// filepath.Join places an admitted name below the directory it is joined onto
// when the base names a directory at all and Join can rebuild that directory's
// own spelling, which takes three clauses together. The base's starting point
// survives cleaning, that is
// filepath.IsAbs(base) == filepath.IsAbs(filepath.Clean(base)); cleaning the
// cleaned base again leaves it unchanged; and on Windows the base carries no
// colon below its volume designator. One base breaks each clause and loses the
// promise: the Plan 9 extraction directory "./#c", where the admitted name
// "time" joins to "#c/time", starting at the kernel device rather than in the
// working directory; `\??\C:`, which cleans to `\??\C:.` and then to
// `\??\C:..`, a different directory; and "logs:", where Join inserts no
// separator, so "x" joins to "logs:x", a sibling rather than a child. A
// Windows volume object or an incomplete UNC name (`\\.\C:`, `\\server`) meets
// all three clauses and still names no directory, and [Root.Contains] compares
// those by their spelling alone, so it answers false for the joined name. A
// caller working relative to the directory it opened under the base's own
// spelling (os.Root, os.OpenRoot) needs none of this.
//
// It is filepath.IsLocal plus one arm. IsLocal refuses an empty name, an
// absolute name, a name rooted on the current Windows drive, a
// volume-qualified name, a Windows reserved device name and a name carrying a
// colon ("report::$DATA", the default NTFS stream of "report"). Neither
// filepath.IsAbs nor a volume-designator test is that refusal on Windows: both
// are false for `\..\leaf`, which is rooted on the current drive, and
// filepath.Clean CLAMPS its traversal at that root (`\..\leaf` cleans to
// `\leaf`) while filepath.Join re-attaches the unclamped traversal to a
// relative base, so filepath.Join("data", `\..\leaf`) is "leaf", a sibling of
// "data".
//
// The added arm is Plan 9's. filepath.IsLocal reads filepath.IsAbs BEFORE it
// cleans (Go 1.27.4 internal/filepathlite/path.go, unixIsLocal), so it accepts
// "./#c/time", whose cleaned form "#c/time" is an absolute device path that
// filepath.Join re-exposes even under the extraction directory ".". Testing
// filepath.IsAbs on the cleaned name refuses it.
//
// IsLocalName judges admission, never byte validity: a name carrying a NUL
// byte, or any other byte the target filesystem refuses, is judged on its
// spelling alone, and a Windows name that Win32 normalization later strips to
// another accepted name ("report." and "report " both alias "report") is
// admitted as written. An extractor that must not overwrite an existing file
// creates it exclusively at open rather than relying on two names being
// distinct.
func IsLocalName(name string) bool {
	return filepath.IsLocal(name) && !filepath.IsAbs(filepath.Clean(name))
}

// HasDotDot reports whether p contains a ".." path COMPONENT, examined AS
// WRITTEN. It is this package's second axis — syntactic hygiene — and it takes
// no root, because it asks nothing about where p points: only whether the path a
// caller was handed spells a traversal at all.
//
// p is NOT cleaned, and that is the whole of the difference from [RelEscapes].
// The two give OPPOSITE answers on exactly the inputs that matter:
// "/run/secrets/../../etc/shadow" cleans to "/etc/shadow", which leaves no root,
// so RelEscapes reports false — while this function reports true, because the
// traversal is written. Reach for [RelEscapes] when the question is "after
// normalization, does this name leave its root": an archive entry about to be
// joined, a configured sub-path resolved against a base. Reach for this function
// when the question is "was I handed a path with traversal in it": a
// config-supplied credential path, a backup destination, a value a human was
// supposed to spell plainly. Such a path is not suspicious because of where it
// resolves — it is suspicious because a legitimate one would not have been
// written that way — and answering that question with RelEscapes converts a
// deliberate refusal into an acceptance.
//
// The components are taken from filepath.ToSlash(p) split on "/". ToSlash
// rewrites "\" to "/" ONLY on Windows: on Unix a backslash is a legal filename
// byte, so `a\..\b` is ONE component and must NOT read as traversal; on
// Windows it IS a separator, so the same string is three components and must.
// A split on both characters refuses a legal Unix filename, a split on
// filepath.Separator alone misses the Windows traversal, and
// strings.Contains(p, "..") refuses ordinary names like "key..v2" everywhere.
//
// The components are taken AFTER the path's volume designator, because on
// Windows a drive-relative path fuses the traversal onto the volume: the
// components of `C:..\probe` are "C:.." and "probe", so a walk over the whole
// string finds no ".." while the path still names the parent of that drive's
// current directory. filepath.VolumeName owns the volume grammar — "C:" for a
// drive, `\\host\share` for a UNC share, `\\?\C:` for a device path, and ""
// on every non-Windows platform, where `C:..` is an ordinary file name and
// goes on reading as one.
//
// Only an exact ".." component counts — "...", "..extras" and "a..b" are not
// traversing. The empty string has no components and is false. A ".." anywhere
// in the path is true — first, last, or buried in the middle, which is the
// case cleaning would have hidden.
//
// HasDotDot judges nothing else: nothing about absoluteness or locality
// ([IsLocalName] owns that refusal), nothing about whether p is otherwise
// cleanly written (pair with [IsCanonical] for that), and nothing about what p
// resolves to — a symlink component is invisible to it. It judges hygiene,
// never BYTE VALIDITY: a path carrying a NUL byte, or any other byte the
// target filesystem refuses, is judged on its components alone and passes
// when none of them is "..". Byte validity belongs to the caller, or to the
// layer that opens the file — go/filesafe refuses a NUL at that boundary.
// Deciding it here would make this predicate mean "traversal-free AND
// well-formed", two answers under one name.
//
// HasDotDot answers for every string, ABSOLUTE PATHS INCLUDED, because that is
// what a caller judging a configured path holds. filepath.VolumeName decides
// where the components begin, so a Windows device volume, which is the whole
// spelling of `\\?\C:..`, leaves no component to walk and the answer is false:
// `\\?\` tells Windows to skip path parsing, so ".." is a literal name there
// rather than a traversal.
func HasDotDot(p string) bool {
	// filepath.ToSlash and filepath.FromSlash both replace one byte with one
	// byte, so a volume length measured on p indexes the slash-written copy too.
	return hasDotDotAfterVolume(filepath.ToSlash(p), len(filepath.VolumeName(p)))
}

// hasDotDotAfterVolume reports whether slashed, a path whose separators are
// already "/", holds a ".." component after its leading volLen bytes of volume
// designator.
//
// Taking volLen as a parameter is what makes the Windows rule testable on a
// platform that has no volumes: the caller supplies the only platform-dependent
// value, and this walk is the same total function everywhere.
func hasDotDotAfterVolume(slashed string, volLen int) bool {
	for component := range strings.SplitSeq(slashed[volLen:], "/") {
		if component == ".." {
			return true
		}
	}
	return false
}

// IsCanonical reports whether p is already in filepath.Clean form — cleaning
// it would change nothing. It is the other half of the hygiene axis, and it
// needs no root either.
//
// Refusing a non-canonical path refuses in one test the whole class of
// spellings a later normalization would silently rewrite: a trailing
// separator, a doubled separator, a "." component, a traversal buried
// mid-path. Canonicality is NOT hygiene, which is why this is a separate
// predicate rather than a stricter [HasDotDot]: ".." and "../dumps" are
// perfectly canonical, so a canonicality test alone accepts a leading
// traversal. The composed rule a validating caller wants is the OR of both,
// !IsCanonical(p) || HasDotDot(p). That rule judges a path AS WRITTEN and takes
// no root, so it admits a clean absolute path: a configured
// "/run/secrets/token" passes both halves and reaches the open.
//
// Canonicality also bounds the disagreement between the two axes, for a
// relative name that carries no volume designator and begins with no
// separator: Clean leaves ".." components only at the FRONT of such a name, so
// a canonical one containing ".." escapes by [RelEscapes] too, and the axes
// diverge only on unclean input, which is precisely what an attacker supplies.
// A Windows drive-relative path is outside that bound: `D:..\probe` is
// canonical and [HasDotDot] reports true, while RelEscapes reports false,
// because the cleaned string begins with the volume rather than with "..".
//
// The test is a string identity against filepath.Clean, so it inherits
// Clean's platform rules: the empty string is not canonical (cleans to "."),
// and on Windows a slash-written path is not canonical either (Clean rewrites
// "a/b" to `a\b`). A caller accepting slash-written input on Windows converts
// with filepath.FromSlash before testing, not after.
//
// Inheriting Clean's platform rules is also what lets a drive-relative
// traversal read as canonical. On Windows Clean leaves the volume designator
// alone, so `C:..` and `C:..\probe` clean to themselves and this predicate
// reports true for both. They are canonical AND traversing, the same shape as
// ".." and "../dumps", which is why the composed rule above is an OR:
// [HasDotDot] is the half that refuses them.
//
// Canonicality is not well-formedness either. A NUL byte alone does not
// affect canonicality: "a\x00b" is canonical and "./a\x00b" is not, exactly as
// the same two names read without it. This predicate and [HasDotDot] judge
// hygiene only; byte validity belongs to the caller, or to the layer that
// opens the file, where go/filesafe refuses a NUL.
//
// IsCanonical answers for every string, ABSOLUTE PATHS INCLUDED, because it is
// identity against one filepath.Clean and nothing more. Clean reaches no fixed
// point on every Windows device spelling: `\??\C:` cleans to `\??\C:.` and that
// cleans to `\??\C:..`, so a path that has already been cleaned once can still
// report false.
func IsCanonical(p string) bool {
	return p == filepath.Clean(p)
}
