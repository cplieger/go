package pathinside_test

import (
	"fmt"
	"path/filepath"

	"github.com/cplieger/go/core/pathinside"
)

// ExampleRoot_Contains shows the four answers that matter: the root itself is
// inside, a real descendant is inside, a sibling whose name merely extends the
// root's is not, which is the case a strings.HasPrefix test accepts, and a
// traversal out of the root is not. The Root is a plain conversion, made once.
// On Windows these spellings carry no volume designator and are rooted on the
// current drive, with the same four answers.
func ExampleRoot_Contains() {
	root := pathinside.Root("/srv/data")
	fmt.Println(root.Contains("/srv/data"))
	fmt.Println(root.Contains("/srv/data/2026/report.csv"))
	fmt.Println(root.Contains("/srv/data-evil/report.csv"))
	fmt.Println(root.Contains("/srv/data/../../etc/passwd"))
	// Output:
	// true
	// true
	// false
	// false
}

// ExampleRelEscapes validates an archive entry name before it is joined onto an
// extraction directory, which is untrusted RELATIVE input and so takes the
// admission rule. A traversal is refused by RelEscapes, asked first so it keeps
// its own message; a name that merely begins with two dots is a name, not a
// traversal. IsLocalName refuses what is left: an empty name, an absolute name,
// a name rooted on the current Windows drive, a volume-qualified one, a
// reserved device name, a name carrying a colon, and a name whose cleaned form
// is a Plan 9 device path.
func ExampleRelEscapes() {
	for _, name := range []string{"docs/readme.md", "../../etc/passwd", "..extras/movie.mkv", "/etc/passwd", ""} {
		switch {
		case name == "":
			fmt.Printf("%-22q refused: the archive holds an entry with an empty name\n", name)
		case pathinside.RelEscapes(name):
			fmt.Printf("%-22q refused: escapes the extraction directory\n", name)
		case !pathinside.IsLocalName(name):
			fmt.Printf("%-22q refused: not a local relative name\n", name)
		default:
			fmt.Printf("%-22q accepted\n", name)
		}
	}
	// Output:
	// "docs/readme.md"       accepted
	// "../../etc/passwd"     refused: escapes the extraction directory
	// "..extras/movie.mkv"   accepted
	// "/etc/passwd"          refused: not a local relative name
	// ""                     refused: the archive holds an entry with an empty name
}

// ExampleIsLocalName shows the admission rule on its own, for a caller that
// needs one refusal rather than three: a name is admitted when filepath.Join
// places it below the directory it is joined onto. It refuses an absolute name
// and a traversal alike, so it is the rule for a name from outside and never
// for a configured path, which is normally absolute.
func ExampleIsLocalName() {
	for _, name := range []string{"docs/readme.md", "..extras/movie.mkv", "..", "/etc/passwd", ""} {
		fmt.Printf("%-22q %v\n", name, pathinside.IsLocalName(name))
	}
	// Output:
	// "docs/readme.md"       true
	// "..extras/movie.mkv"   true
	// ".."                   false
	// "/etc/passwd"          false
	// ""                     false
}

// ExampleHasDotDot judges config-supplied values on their own, with no root to
// compare them against: a path a human was supposed to spell plainly is refused
// when it spells a traversal, whatever it resolves to. This is a hygiene check,
// so the absolute credential paths below are the supported input and take no
// admission rule. The last two are ordinary names — two adjacent dots inside a
// component are not a traversal, which is what a strings.Contains test gets
// wrong.
func ExampleHasDotDot() {
	for _, p := range []string{"/run/secrets/pgpass", "/run/secrets/../../etc/shadow", "/dumps/a..b", "key..v2"} {
		fmt.Printf("%-32s %v\n", p, pathinside.HasDotDot(p))
	}
	// Output:
	// /run/secrets/pgpass              false
	// /run/secrets/../../etc/shadow    true
	// /dumps/a..b                      false
	// key..v2                          false
}

// ExampleIsCanonical shows the composed hygiene rule a validating caller wants,
// !IsCanonical(p) || HasDotDot(p), and why it takes both halves: an unclean
// spelling is refused by canonicality alone, while a leading traversal is
// perfectly canonical and is refused only by HasDotDot. The rule judges a path
// as written and takes no root, so a clean absolute directory is accepted,
// which is what a configured value needs. Each path is judged in this
// platform's spelling, because Clean rewrites a slash to a backslash on
// Windows, and printed as written so the output is the same everywhere.
func ExampleIsCanonical() {
	for _, p := range []string{"/dumps", "/dumps/", "/dumps/./nightly", "..", "../dumps"} {
		native := filepath.FromSlash(p)
		accepted := pathinside.IsCanonical(native) && !pathinside.HasDotDot(native)
		fmt.Printf("%-18s canonical=%-5v traversing=%-5v accepted=%v\n", p, pathinside.IsCanonical(native), pathinside.HasDotDot(native), accepted)
	}
	// Output:
	// /dumps             canonical=true  traversing=false accepted=true
	// /dumps/            canonical=false traversing=false accepted=false
	// /dumps/./nightly   canonical=false traversing=false accepted=false
	// ..                 canonical=true  traversing=true  accepted=false
	// ../dumps           canonical=true  traversing=true  accepted=false
}
