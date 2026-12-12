package alertrules

import (
	"runtime"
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
