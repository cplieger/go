package alertrules

import (
	"regexp"
	"slices"
	"testing"
)

// FuzzLiterals_exact checks that a pattern literals reads as a list
// matches, anchored as Prometheus anchors it, exactly the strings of that
// list: each of them, and no probe outside them.
func FuzzLiterals_exact(f *testing.F) {
	for _, seed := range []string{
		`ok|failed`, `fetch|feed`, `a|b|c`, `ok|`, `\Qa|b\E|c`, `(?:a|b)(?:c|d)`, `ab|ac|ad`,
		`[a-c]x`, `(ok|failed)`, `(?i)ok`, `[a-z]`, `fa.*`, `^ok`, `o{1}k`, `[^a]`, `a\.b|a\|b`,
	} {
		f.Add(seed)
	}
	alphabet := []string{"", "a", "b", "c", "x", ".", "|", "\n", "A"}
	f.Fuzz(func(t *testing.T, pattern string) {
		if len(pattern) > 32 {
			return
		}
		re, err := regexp.Compile(anchored(pattern))
		if err != nil {
			return
		}
		list, ok := literals(pattern)
		if !ok {
			return
		}
		if len(list) > len(pattern)+1 {
			t.Fatalf("literals(%q) = %q, more strings than a list of its length holds", pattern, list)
		}
		probes := slices.Clone(alphabet)
		for _, v := range list {
			if !re.MatchString(v) {
				t.Fatalf("literals(%q) gives %q, which the pattern does not match", pattern, v)
			}
			for _, a := range alphabet {
				probes = append(probes, v+a, a+v)
			}
			if v != "" {
				probes = append(probes, v[1:], v[:len(v)-1])
			}
		}
		for _, p := range probes {
			if re.MatchString(p) && !slices.Contains(list, p) {
				t.Fatalf("literals(%q) = %q, but the pattern matches %q too", pattern, list, p)
			}
		}
	})
}
