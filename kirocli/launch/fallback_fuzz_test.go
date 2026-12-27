package launch

import "testing"

func FuzzParseFallback_roundtrip(f *testing.F) {
	f.Add(Fallback{NodeVersion, "x"}.String())
	f.Add(fallbackPrefix + "node_unverified: : ")
	f.Add("engine ready")
	f.Fuzz(func(t *testing.T, line string) {
		if got, ok := ParseFallback(line); ok && got.String() != line {
			t.Errorf("ParseFallback(%q).String() = %q", line, got)
		}
	})
}
