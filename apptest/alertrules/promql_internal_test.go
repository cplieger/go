package alertrules

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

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

// A deeply nested alternation is refused without quadratic work per level.
func TestLiteralsRefusesADeepAlternationQuickly(t *testing.T) {
	pattern := strings.Repeat("a(?:", 250) + `[\x{1000}-\x{15ff}]` + strings.Repeat("|x)", 250)
	start := time.Now()
	_, ok := literals(pattern)
	if took := time.Since(start); took > time.Second {
		t.Errorf("literals of a %d-byte nested alternation took %v, want at most 1s", len(pattern), took)
	}
	if ok {
		t.Errorf("literals of a %d-byte nested alternation reads a list, want a refusal", len(pattern))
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
