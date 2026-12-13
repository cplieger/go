package alertrules

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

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

// A class over every rune but one is refused before its runes are listed:
// listing them would allocate a string each.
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

// An alternation of wide classes is refused once it holds more strings
// than a list of its length, before it lists the rest of its alternatives.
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
