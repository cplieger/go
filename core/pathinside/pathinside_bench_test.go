package pathinside_test

import (
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/pathinside"
)

// Every fixture is built at package scope, outside the measured closures: a
// strings.Repeat or `+` inside an AllocsPerRun closure measures the fixture,
// not the function under test.

// Each rung is 16x the previous, so a walk that became quadratic reports ~256x
// instead of ~16x between rungs.
const (
	shallowDepth = 2
	mediumDepth  = 32
	deepDepth    = 512
)

// longComponentBytes separates a per-BYTE cost from a per-COMPONENT cost.
const longComponentBytes = 4096

// boolSink absorbs every predicate result so the compiler cannot discard the
// call being timed.
var boolSink bool

// The containment corpus. Fixtures go through fs (filepath.FromSlash, defined
// in pathinside_test.go) so the literals read as paths while the benchmark
// exercises the platform's real separator.
var (
	benchRoot = pathinside.Root(fs("/srv/data"))

	// benchDeepRoot is deep enough that the LAST-component refusal below has to
	// walk something before it can differ.
	benchDeepRoot = pathinside.Root(fs("/srv/data/" + strings.Repeat("c/", deepDepth) + "x"))

	// The accept path at each ladder rung: a real descendant, cleanly written.
	containedShallow = containedPath(shallowDepth)
	containedMedium  = containedPath(mediumDepth)
	containedDeep    = containedPath(deepDepth)

	// escapeFirstComponent diverges from benchRoot at the very first component,
	// so Rel's comparison loop breaks immediately.
	escapeFirstComponent = fs("/etc/" + strings.Repeat("c/", deepDepth) + "leaf.txt")

	// escapeLastComponent is a sibling of benchDeepRoot differing only in its
	// final component, so Rel walks every component before it can decide. Paired
	// with escapeFirstComponent at a deliberately similar total length.
	escapeLastComponent = fs("/srv/data/" + strings.Repeat("c/", deepDepth) + "y")

	// prefixSibling is the case the library exists for: a directory whose name
	// merely extends the root's, which strings.HasPrefix accepts and this
	// package must refuse.
	prefixSibling = fs("/srv/data-evil/leaf.txt")

	// uncomparableTarget is relative where benchRoot is absolute, so Contains
	// refuses the pair on absoluteness before filepath.Rel runs. Kept deep on
	// purpose: Rel's own refusal concatenates BOTH paths into its error, so the
	// rel_error row's bytes per op track the input.
	uncomparableTarget = relPath(deepDepth)
)

// The hygiene corpus, judged without a root.
var (
	// No ".." at all, which is HasDotDot's worst case: it must walk every
	// component to answer false.
	hygieneShallow = relPath(shallowDepth)
	hygieneMedium  = relPath(mediumDepth)
	hygieneDeep    = relPath(deepDepth)

	// dotDotFirst, dotDotMiddle and dotDotLast put the traversal at each end and
	// in the middle of an otherwise identical path. HasDotDot returns on the
	// first match, so first is O(1) and last is O(depth).
	dotDotFirst  = fs("../" + strings.Repeat("c/", deepDepth) + "leaf.txt")
	dotDotMiddle = fs(strings.Repeat("c/", deepDepth/2) + "../" + strings.Repeat("c/", deepDepth/2) + "leaf.txt")
	dotDotLast   = fs(strings.Repeat("c/", deepDepth) + "..")

	// longComponent is the byte-cost fixture: one component, no separator.
	longComponent = strings.Repeat("x", longComponentBytes)

	// nonASCII has multi-byte components. These predicates compare bytes and
	// split on a separator byte, so a regression that starts decoding runes
	// shows up here and nowhere else.
	nonASCII = fs("Ünïcødé/日本語/файл.txt/ελληνικά")

	// buriedTraversal is the unclean input the two axes were built to disagree
	// on, and the one RelEscapes/IsCanonical input class that allocates: Clean
	// must build a new string because the result is not a prefix of the input.
	buriedTraversal = fs(strings.Repeat("c/", deepDepth) + "../../etc/shadow")

	// redundantSeparators is the other way Clean is forced to rewrite.
	redundantSeparators = fs("/srv/data//sub///" + strings.Repeat("c//", deepDepth) + "file.txt")
)

// degenerateTargets is the adversarial corpus, held as one set because what
// matters is that the whole class stays cheap.
var degenerateTargets = []string{
	fs("/srv/data"),      // target equals root: contained, and Rel's early return
	fs("/srv/data/"),     // trailing separator on the root itself
	fs("/srv/data/sub/"), // trailing separator on a descendant
	fs("///"),            // nothing but separators
	fs("/"),              // the filesystem root
	"",                   // the empty string
	fs(".."),             // a bare traversal
	fs("../.."),          // a doubled traversal
	fs("/srv/data/.."),   // a traversal that cancels the root
	fs("..extras/x"),     // a NAME that merely begins with two dots
	fs("key..v2"),        // two dots inside a component
	fs("..."),            // three dots is a directory name
	longComponent,        // one very long component
	nonASCII,             // multi-byte components
}

// containedPath returns an absolute path depth components below benchRoot.
func containedPath(depth int) string {
	return fs("/srv/data/" + strings.Repeat("c/", depth) + "leaf.txt")
}

// relPath returns a clean relative name depth components deep.
func relPath(depth int) string {
	return fs(strings.Repeat("c/", depth) + "leaf.txt")
}

// skipAllocContractOnWindows skips an allocation-contract test on Windows, where
// filepath.ToSlash, which HasDotDot calls, returns a fresh string for any path
// holding a backslash, and a slash-rooted root is not absolute, so Contains hands
// the uncomparable fixture to Clean and Rel. The contracts are Unix ones.
func skipAllocContractOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skipf("allocation contract is Unix-only: on %s filepath.ToSlash "+
			"rewrites backslashes and a slash-rooted path is not absolute", runtime.GOOS)
	}
}

// TestHasDotDotAllocations pins a Unix zero that HasDotDot itself decides: there
// filepath.ToSlash and filepath.VolumeName return their input and the walk uses
// strings.SplitSeq. strings.Split in place of strings.SplitSeq, or any rewrite
// that materializes the components, passes every behavioural test in this repo.
//
// No t.Parallel: testing.AllocsPerRun pins GOMAXPROCS to 1 and measures
// process-wide allocation, so a parallel sibling's allocations land here.
func TestHasDotDotAllocations(t *testing.T) {
	skipAllocContractOnWindows(t)

	tests := map[string]string{
		"clean shallow path":         hygieneShallow,
		"clean deep path":            hygieneDeep,
		"traversal first component":  dotDotFirst,
		"traversal middle component": dotDotMiddle,
		"traversal last component":   dotDotLast,
		"bare traversal":             fs(".."),
		"buried traversal":           buriedTraversal,
		"redundant separators":       redundantSeparators,
		"trailing separator":         fs("/srv/data/sub/"),
		"only separators":            fs("///"),
		"empty string":               "",
		"long single component":      longComponent,
		"non-ascii components":       nonASCII,
		"names that merely dot":      fs("key..v2/.../..extras/a..b"),
	}

	for desc, p := range tests {
		t.Run(sub(desc), func(t *testing.T) {
			if got := testing.AllocsPerRun(200, func() {
				boolSink = pathinside.HasDotDot(p)
			}); got != 0 {
				t.Errorf("HasDotDot(%s) allocated %v times per run, want 0: the "+
					"hygiene axis judges a path as written and must not build one",
					short(p), got)
			}
		})
	}
}

// TestRootContainsUncomparableRefusalAllocations pins Contains' own work before
// filepath.Rel at zero on Unix: an absolute root against a relative target runs
// only the volume and device helpers and the absoluteness refusal, never Clean
// or Rel. An allocating helper, or a refusal moved after Rel, keeps every answer.
//
// No t.Parallel, for the reason TestHasDotDotAllocations gives.
func TestRootContainsUncomparableRefusalAllocations(t *testing.T) {
	skipAllocContractOnWindows(t)

	if got := testing.AllocsPerRun(200, func() {
		boolSink = benchRoot.Contains(uncomparableTarget)
	}); got != 0 {
		t.Errorf("Root(%s).Contains(%s) allocated %v times per run, want 0: an "+
			"absolute root against a relative target is refused before filepath.Rel, "+
			"and nothing before that refusal may build a string",
			short(string(benchRoot)), short(uncomparableTarget), got)
	}
}

// BenchmarkRootContains measures the containment accept path across depths.
//
// Size-parameterised because the cost model is the claim: filepath.Rel compares
// components pairwise in one forward pass, so 16x the components should cost
// roughly 16x, not 256x.
func BenchmarkRootContains(b *testing.B) {
	cases := []struct {
		name   string
		target string
	}{
		{"contained_depth_" + strconv.Itoa(shallowDepth), containedShallow},
		{"contained_depth_" + strconv.Itoa(mediumDepth), containedMedium},
		{"contained_depth_" + strconv.Itoa(deepDepth), containedDeep},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				boolSink = benchRoot.Contains(tc.target)
			}
		})
	}
}

// BenchmarkRootContainsRefusal measures containment's refusals of a long target,
// the number that matters under attack, since none is a shape a caller chooses.
//
// The first two rows are a deliberate pair at a similar total length: diverging
// at the FIRST component copies nearly the whole target into Rel's "../" result
// and diverging at the LAST walks every component first, so neither is a cheap
// refusal to route hostile input through. uncomparable_pair is the refusal
// Contains makes itself, on absoluteness, before Rel runs. rel_error is Rel's
// own refusal of a target it cannot reach from a root above the current
// directory, whose error message concatenates both paths.
func BenchmarkRootContainsRefusal(b *testing.B) {
	cases := []struct {
		name   string
		root   pathinside.Root
		target string
	}{
		{"escape_at_first_component", benchRoot, escapeFirstComponent},
		{"escape_at_last_component", benchDeepRoot, escapeLastComponent},
		{"prefix_sibling", benchRoot, prefixSibling},
		{"uncomparable_pair", benchRoot, uncomparableTarget},
		{"rel_error", pathinside.Root(fs("../data")), uncomparableTarget},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			if tc.root.Contains(tc.target) {
				b.Fatalf("Root(%s).Contains(%s) = true, want false: this benchmark "+
					"must measure the refusal path", short(string(tc.root)), short(tc.target))
			}
			b.ReportAllocs()
			for b.Loop() {
				boolSink = tc.root.Contains(tc.target)
			}
		})
	}
}

// BenchmarkHasDotDot measures the hygiene axis's worst case across depths: a
// path with no traversal anywhere, so every component is examined.
//
// Size-parameterised because a rewrite to strings.Split would allocate a slice
// proportional to the component count, which shows up as a step change in B/op
// far larger at 512 components than at 32. The ladder starts at 32 because a
// two-component path measures fixed call overhead rather than walking.
func BenchmarkHasDotDot(b *testing.B) {
	cases := []struct {
		name string
		path string
	}{
		{"clean_depth_" + strconv.Itoa(mediumDepth), hygieneMedium},
		{"clean_depth_" + strconv.Itoa(deepDepth), hygieneDeep},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			if pathinside.HasDotDot(tc.path) {
				b.Fatalf("HasDotDot(%s) = true, want false: this benchmark must "+
					"measure the full walk", short(tc.path))
			}
			b.ReportAllocs()
			for b.Loop() {
				boolSink = pathinside.HasDotDot(tc.path)
			}
		})
	}
}

// BenchmarkHasDotDotPosition measures the early-out by moving the traversal from
// the front of a path to its end, holding everything else identical.
//
// HasDotDot returns on the first ".." component, so first is O(1) and last is
// O(depth). Two series rather than one, because the RELATIONSHIP between them is
// the regression signal: if they ever converge, the loop stopped returning early
// and now examines every component of every path it is handed — invisible to
// every behavioural test in this repo, because the answer never changes.
func BenchmarkHasDotDotPosition(b *testing.B) {
	cases := []struct {
		name string
		path string
	}{
		{"dotdot_at_first_component", dotDotFirst},
		{"dotdot_at_last_component", dotDotLast},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			if !pathinside.HasDotDot(tc.path) {
				b.Fatalf("HasDotDot(%s) = false, want true: this benchmark must "+
					"measure a path that does hold a traversal", short(tc.path))
			}
			b.ReportAllocs()
			for b.Loop() {
				boolSink = pathinside.HasDotDot(tc.path)
			}
		})
	}
}

// BenchmarkHasDotDotShape separates the cost variable the depth ladder cannot:
// bytes, as distinct from components. The path is multi-byte throughout, so a
// rewrite that decoded runes would move this series sharply and leave the ASCII
// ladder flat.
//
// A series of its own rather than a row in the degenerate corpus below, which
// would dilute a 4x regression on one of fourteen inputs to a 1.2x move on the
// corpus total, under the tracker's 150% threshold.
func BenchmarkHasDotDotShape(b *testing.B) {
	cases := []struct {
		name string
		path string
	}{
		{"non_ascii_components", nonASCII},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				boolSink = pathinside.HasDotDot(tc.path)
			}
		})
	}
}

// BenchmarkRelEscapes measures the containment rule's rootless half.
//
// canonical_depth_512 is the whole cost model: filepath.Clean walks the entire
// path before the separator-precise prefix test reads the first two bytes, so
// RelEscapes has NO early-out and the hygiene predicate is the cheap way to ask
// whether a name traverses. An escaping row would track it exactly, so only
// unclean_buried_traversal is carried beside it, as the allocating input class.
func BenchmarkRelEscapes(b *testing.B) {
	cases := []struct {
		name string
		rel  string
	}{
		{"canonical_depth_" + strconv.Itoa(deepDepth), hygieneDeep},
		{"unclean_buried_traversal", buriedTraversal},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				boolSink = pathinside.RelEscapes(tc.rel)
			}
		})
	}
}

// BenchmarkIsCanonical measures the hygiene axis's other half, which is one
// filepath.Clean and one string comparison.
//
// Only the canonical case is carried: the path is handed back as a substring, so
// the comparison is a pointer-and-length equality and nothing allocates, which is
// the property a naive rewrite stops special-casing. The unclean side is the same
// Clean rewrite BenchmarkRelEscapes/unclean_buried_traversal already tracks.
func BenchmarkIsCanonical(b *testing.B) {
	cases := []struct {
		name string
		path string
	}{
		{"canonical_depth_" + strconv.Itoa(deepDepth), containedDeep},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				boolSink = pathinside.IsCanonical(tc.path)
			}
		})
	}
}

// BenchmarkDegenerateInputs measures the adversarial corpus: `..` at every
// position, nothing but separators, a trailing separator, the filesystem root,
// the empty string, names that merely begin with two dots, a 4 KiB component,
// multi-byte components, and a target equal to its root.
//
// One series per axis rather than one per input, so one iteration judges the
// whole corpus: divide ns/op by the corpus length before comparing it to any
// single-input series.
func BenchmarkDegenerateInputs(b *testing.B) {
	b.Run("containment_corpus", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, target := range degenerateTargets {
				boolSink = benchRoot.Contains(target)
			}
		}
	})

	b.Run("hygiene_corpus", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			// Each result folds into acc (!= is XOR on bools) rather than
			// overwriting one shared sink three times: a dead store is exactly the
			// shape a compiler may remove along with the pure call that fed it.
			acc := false
			for _, p := range degenerateTargets {
				acc = acc != pathinside.HasDotDot(p)
				acc = acc != pathinside.IsCanonical(p)
				acc = acc != pathinside.RelEscapes(p)
			}
			boolSink = acc
		}
	})
}

// sub turns a case description into a subtest name -run can address: no spaces
// and, critically, no "/", which -run reads as its path separator. Path fixtures
// are full of slashes, so they stay in the case DATA and never in its name.
func sub(desc string) string {
	return strings.ReplaceAll(desc, " ", "_")
}

// short renders a path for a failure message: quoted in full when it is short
// enough to read, and as a quoted head plus a byte count when it is not, since a
// whole 512-component path buries the rest of the line. The head is trimmed to a
// rune boundary: these fixtures are deliberately non-ASCII in places, and a cut
// through a multi-byte rune reads like corrupted input rather than a truncated
// one.
func short(p string) string {
	const maxQuoted = 48
	if len(p) <= maxQuoted {
		return strconv.Quote(p)
	}
	head := strings.ToValidUTF8(p[:maxQuoted], "")
	return strconv.Quote(head) + "\u2026 (" + strconv.Itoa(len(p)) + " bytes)"
}
