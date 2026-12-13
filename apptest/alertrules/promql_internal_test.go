package alertrules

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/VictoriaMetrics/metricsql"
	"github.com/cplieger/go/measure/v3"
)

func TestLinuxOnlyFamiliesAreServedOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("measure serves these families on Linux only")
	}
	fams, err := measure.NewRegistry("x").Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range linuxOnly {
		if _, ok := measure.Find(fams, name); !ok {
			t.Errorf("a fresh registry on Linux does not serve %s", name)
		}
	}
}

// A class over every rune but one is refused once its runes outgrow the
// pattern: listing them all would allocate a string each.
func TestLiteralsRefusesAWideClassUnlisted(t *testing.T) {
	var ok bool
	allocs := testing.AllocsPerRun(1, func() { _, ok = literals(`[^a]`) })
	if ok {
		t.Error(`literals("[^a]") reads a list, want a refusal`)
	}
	if allocs > 100 {
		t.Errorf(`literals("[^a]") allocates %v times, want at most 100`, allocs)
	}
}

// An alternation of wide classes is refused once its strings outgrow the
// pattern, before it lists the rest of its alternatives.
func TestLiteralsRefusesAWideAlternationUnlisted(t *testing.T) {
	alts := make([]string, 80)
	for k := range alts {
		lo := 0x1000 + k*0x400
		alts[k] = fmt.Sprintf(`%02d[\x{%x}-\x{%x}]`, k, lo, lo+0x3ff)
	}
	pattern := strings.Join(alts, "|")
	var ok bool
	allocs := testing.AllocsPerRun(1, func() { _, ok = literals(pattern) })
	if ok {
		t.Errorf("literals of %d alternatives reads a list, want a refusal", len(alts))
	}
	if allocs > 20000 {
		t.Errorf("literals of %d alternatives allocates %v times, want at most 20000", len(alts), allocs)
	}
}

// A pattern whose strings hold more bytes than the pattern is refused
// before it builds them, since a list writes each string in full.
func TestLiteralsRefusesAListLongerThanItsPattern(t *testing.T) {
	for _, pattern := range []string{
		strings.Repeat("a(?:", 250) + `[\x{1000}-\x{15ff}]` + strings.Repeat("|x)", 250),
		strings.Repeat("aaaaaaaaaa(?:", 300) + `[\x{1000}-\x{2194}]` + strings.Repeat("|x)", 300),
		strings.Repeat("a", 20000) + `[\x{1000}-\x{4fff}]`,
		`aaaaaaaaaa(?:bb|cc|dd)`,
		`aaaaaaaaaa(?i:b)`,
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, ok := literals(pattern)
		runtime.ReadMemStats(&after)
		if ok {
			t.Errorf("literals of a %d-byte pattern reads a list, want a refusal", len(pattern))
		}
		if took := after.TotalAlloc - before.TotalAlloc; took >= 16<<20 {
			t.Errorf("literals of a %d-byte pattern allocates %d bytes, want under 16 MB", len(pattern), took)
		}
	}
}

// A factored list whose strings hold fewer bytes than its pattern is read.
func TestLiteralsReadsAFactoredList(t *testing.T) {
	got, ok := literals(`fail(?:ed|ure)`)
	if want := []string{"failed", "failure"}; !ok || !slices.Equal(got, want) {
		t.Errorf("literals(`fail(?:ed|ure)`) = %q, %v, want %q, true", got, ok, want)
	}
}

// A pattern holding a rune UTF-8 cannot encode is refused: such a rune
// matches U+FFFD or nothing, depending on how the pattern is compiled.
func TestLiteralsRefusesASurrogate(t *testing.T) {
	for _, pattern := range []string{
		`[\x{D800}-\x{DFFF}]`, `[\x{D7FF}-\x{E000}]`, `a[\x{D800}-\x{DFFF}]`, `\x{D800}|ok`, `\x{D800}(?:a|b)`,
		`a\x{D800}`, `ab\x{D800}(?:c|d)`, `a\x{D800}b`, `ab\x{D800}c(?:d|e)`,
	} {
		if got, ok := literals(pattern); ok {
			t.Errorf("literals(`%s`) = %q, true, want a refusal", pattern, got)
		}
	}
}

// admits compares an = or != value, never compiling it as a pattern: n.a
// is not nXa.
func TestAdmitsEqualityIsNotAPattern(t *testing.T) {
	is := metricsql.LabelFilter{Label: "result", Value: "n.a"}
	isNot := is
	isNot.IsNegative = true
	for _, c := range []struct {
		lf     metricsql.LabelFilter
		values []string
		want   bool
	}{
		{is, []string{"n.a", "nXa"}, true},
		{is, []string{"nXa"}, false},
		{isNot, []string{"n.a", "nXa"}, true},
	} {
		on := map[string][]metricsql.LabelFilter{"result": {c.lf}}
		if got := admits(map[string][]string{"result": c.values}, on); got != c.want {
			t.Errorf("admits(%q, %+v) = %v, want %v", c.values, c.lf, got, c.want)
		}
	}
}

// Prometheus 3 parses a matcher's pattern with "." matching a newline.
func TestPromRegexpDotMatchesNewline(t *testing.T) {
	re, err := promRegexp("a.b")
	if err != nil {
		t.Fatal(err)
	}
	if !re.MatchString("a\nb") {
		t.Errorf(`promRegexp("a.b") does not match "a\nb"`)
	}
}
