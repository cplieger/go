// Package pathinside judges path names along two separate axes.
//
// Containment needs a root and asks where a path points: is this cleaned
// target the same as this root, or beneath it? [Root.Contains] and
// [RelEscapes] answer it.
//
// Hygiene needs no root and asks how a path is written: does it spell a
// traversal, and is it in cleaned form? [HasDotDot] and [IsCanonical] answer
// it.
//
// All four answer for EVERY string, absolute paths included, because that is
// what a caller judging a configured credential path, backup destination or
// watch root holds. Each one's godoc states what it answers and the platform
// rule it inherits.
//
// The axes disagree on unclean input, which is what an attacker supplies.
// Containment cleans first, so "/run/secrets/../../etc/shadow" cleans to
// "/etc/shadow" and passes. Hygiene never cleans, so the same path fails.
// Answering a hygiene question with a containment function turns a refusal
// into an acceptance. On canonical input the two agree for a relative name
// with no volume designator and no leading separator, because filepath.Clean
// leaves ".." only at the front of such a name; a Windows drive-relative path
// such as `D:..\probe` is the exception, canonical and traversing while
// [RelEscapes] reports false.
//
// Every check here is lexical. They compare names and resolve nothing, so
// a symlink inside the root is still inside it. Code that opens, writes or
// removes through the path also wants the confinement os.Root enforces.
// [Root.Contains] inherits filepath.Rel's case folding on Windows.
// docs/contract.md has the full contract.
//
// Standard library only, zero dependencies.
//
// # Admitting an untrusted relative name
//
// A name that arrives from outside, an archive entry or a request-supplied
// sub-path, is admitted by one call:
//
//	if !pathinside.IsLocalName(name) {
//		return fmt.Errorf("%q is not a local relative name", name)
//	}
//
// [IsLocalName] is the fail-closed rule filepath.IsLocal(name) &&
// !filepath.IsAbs(filepath.Clean(name)). It refuses an empty name, an
// absolute name, a Windows name rooted on the current drive, a
// volume-qualified name, a reserved device name, a name carrying a colon, and
// a name whose cleaned form is a Plan 9 device path. It judges the NAME: what
// an admitted name buys depends on the base it is joined onto, which must name
// a directory and meet three clauses [IsLocalName] states, which the Windows
// bases "logs:" and `\??\C:` and the Plan 9 base "./#c" each break; a caller
// working relative to the directory it opened (os.Root) needs none of them. Ask [RelEscapes] before it
// where a traversal deserves its own message, as the archive example in the
// README does.
//
// A hygiene check needs no admission rule and must not use one: the path it
// judges is usually absolute, and IsLocalName refuses every absolute path.
//
// # The pairs Root.Contains compares
//
// [Root.Contains] takes a root and a target rather than one name, and it
// compares a pair on one side of the absolute boundary: two relative names
// read under the same starting directory, or two absolute paths on one
// volume, which covers an ordinary slash-rooted path on any platform and, on
// Windows, a drive letter or a complete UNC share. It refuses a pair it
// cannot compare rather than guessing.
//
// Windows and Plan 9 each give one directory several spellings, and
// filepath.Clean, filepath.Rel, filepath.IsAbs and filepath.VolumeName
// disagree with one another about them: `\??\C:` has no cleaned fixed point,
// `D:..\probe` is canonical and traversing, `\\.\C:` and `\\.\C:\` are a
// volume object and its root directory, and "#c/.." cleans to ".". Contains
// answers for those spellings too, and docs/contract.md states each answer,
// but the answer is about names rather than about directories.
package pathinside
