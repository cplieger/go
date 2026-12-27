package launch

import "testing"

func TestParseFallback(t *testing.T) {
	for _, reason := range []Reason{NodeUnverified, NodeVersion, LaunchConfig, NotStarted} {
		want := Fallback{reason, "a detail: with a colon"}
		if got, ok := ParseFallback(want.String()); !ok || got != want {
			t.Errorf("ParseFallback(%q) = %+v, %v; want %+v", want, got, ok, want)
		}
	}
	for _, line := range []string{
		"",
		"kiro-cli: " + Fallback{NodeVersion, "x"}.String(),
		Fallback{"node_missing", "x"}.String(),
		fallbackPrefix + "node_version",
	} {
		if got, ok := ParseFallback(line); ok {
			t.Errorf("ParseFallback(%q) = %+v, true; want false", line, got)
		}
	}
}
