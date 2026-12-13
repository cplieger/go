package alertrules

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// FuzzLiterals_exact checks that a pattern literals reads as a list
// matches, compiled as Prometheus compiles it, exactly the strings of that
// list: each of them, and no probe outside them.
func FuzzLiterals_exact(f *testing.F) {
	for _, seed := range []string{
		`ok|failed`, `fetch|feed`, `a|b|c`, `ok|`, `\Qa|b\E|c`, `(?:a|b)(?:c|d)`, `ab|ac|ad`,
		`[a-c]x`, `(ok|failed)`, `(?i)ok`, `[a-z]`, `fa.*`, `^ok`, `o{1}k`, `[^a]`, `a\.b|a\|b`,
		`[of][ka]`, `\P{Any}`, `ok|\P{Any}`, `ok)|(lost`, `ok)(?s:x`, `(?i)b`, `(?i)k`, `ok^`, `x(?i:b)`, `(?i:b)x`, `ab(?:)[xy]`,
		`[\x{D800}-\x{DFFF}]`, `\x{D800}|ok`, `a\x{D800}`,
	} {
		f.Add(seed)
	}
	alphabet := []string{"", "a", "b", "c", "x", ".", "|", "\n", "A"}
	f.Fuzz(func(t *testing.T, pattern string) {
		if len(pattern) > 32 {
			return
		}
		re, err := promRegexp(pattern)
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
			probes = append(probes, folded(v)...)
		}
		for _, p := range probes {
			if re.MatchString(p) && !slices.Contains(list, p) {
				t.Fatalf("literals(%q) = %q, but the pattern matches %q too", pattern, list, p)
			}
		}
	})
}

// folded is each string v becomes with one rune swapped for another of its
// case-fold orbit.
func folded(v string) []string {
	var out []string
	runes := []rune(v)
	for i, r := range runes {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			out = append(out, string(runes[:i])+string(f)+string(runes[i+1:]))
		}
	}
	return out
}

// FuzzLiterals_plainList checks that literals reads a plain list, its
// comma-separated input with each value quoted and joined by bars, as
// exactly those values.
func FuzzLiterals_plainList(f *testing.F) {
	for _, seed := range []string{
		`ok,failed`, `fetch,feed`, `failed,fatal`, `a,b,c`, `ok,`, `a|b,c`, `n.a,ok`,
		`ab,ac,bb,bc`, `x,xa,xab`, `ok,ok`, `a,ab,b`, `abc,abd,xyz`, `B,b`, `K,k`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64 || !utf8.ValidString(input) {
			return
		}
		var want, quoted []string
		for v := range strings.SplitSeq(input, ",") {
			if !slices.Contains(want, v) {
				want = append(want, v)
				quoted = append(quoted, regexp.QuoteMeta(v))
			}
		}
		pattern := strings.Join(quoted, "|")
		got, ok := literals(pattern)
		if !ok {
			t.Fatalf("literals(%q) refuses the plain list %q", pattern, want)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("literals(%q) = %q, want %q", pattern, got, want)
		}
	})
}
