package alertrules

import (
	"regexp"
	"regexp/syntax"
	"testing"

	"github.com/VictoriaMetrics/metricsql"
)

// probes is every string of up to two characters over an alphabet of the
// bytes the scanner treats specially, plus letters, a digit and a newline.
var probes = func() []string {
	alphabet := []string{"a", "x", "!", "]", "-", ":", "|", "[", "1", "B", "\n"}
	out := []string{""}
	for _, c := range alphabet {
		out = append(out, c)
		for _, d := range alphabet {
			out = append(out, c+d)
		}
	}
	return out
}()

// FuzzTopAlternatives_partition checks that each alternative of a value
// metricsql accepts compiles as seriesMatcher compiles it, and that the
// alternatives together match exactly the strings the whole value matches.
func FuzzTopAlternatives_partition(f *testing.F) {
	for _, seed := range []string{
		`(?:(a)|b)`, `(?:(a|b)(c|d))`, `\Qa|b\E|c`, `[]|]|a`, `[^]|]a|b`, `[\]|]a|b`,
		`(?i:a)|b`, `(?P<n>a)|b`, `a|(?i)b`, `((a)|b)`, `(?)a|b`, `fetc)(h|x`,
		`fetch|[!-[:x:][]|x]`, `[!-[:x:])]|(fetch`, `[a-\x{7A}-[:alpha:]|x]`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if len(v) > 32 {
			return
		}
		whole, err := metricsql.CompileRegexpAnchored(v)
		if err != nil {
			return
		}
		pieces := topAlternatives(v)
		var compiled []*regexp.Regexp
		for _, p := range pieces {
			re, err := regexp.Compile("^(?s:" + p + ")$")
			if err != nil {
				t.Fatalf("topAlternatives(%q) yields %q, which does not compile: %v", v, p, err)
			}
			compiled = append(compiled, re)
		}
		if pieces == nil {
			return
		}
		if _, err := syntax.Parse(v, syntax.Perl|syntax.DotNL); err != nil {
			return
		}
		dotAll := regexp.MustCompile("^(?s:" + v + ")$")
		for _, s := range probes {
			hit := false
			for _, re := range compiled {
				hit = hit || re.MatchString(s)
			}
			if want := dotAll.MatchString(s); hit != want {
				t.Fatalf("topAlternatives(%q) = %q: the alternatives match %q %v, the whole value %v (metricsql's form %v)", v, pieces, s, hit, want, whole.MatchString(s))
			}
		}
	})
}
