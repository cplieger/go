package textfold

import (
	"strings"
	"testing"
)

// theLongWay folds s through the tables, which a letter outside ASCII asks for.
func theLongWay(s string) string { return strings.TrimSuffix(Fold(s+"\u00e9"), "e") }

func TestFold_ASCIIAsThroughTheTables(t *testing.T) {
	for r := range rune(128) {
		for _, s := range []string{string(r), "a" + string(r) + "B", string(r) + string(r)} {
			if got, want := Fold(s), theLongWay(s); got != want {
				t.Errorf("Fold(%q) = %q, through the tables %q", s, got, want)
			}
		}
	}
}

func BenchmarkFold_ASCII(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = Fold("Lightweight and flexible command-line JSON processor for the shell")
	}
}
