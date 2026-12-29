package secretscan

import (
	"math"
	"regexp"
	"strings"
	"sync"
)

// MaxInput is the most bytes of s that [Match] reads. A secret that starts
// past it is not found, and one that crosses it is judged on its part before
// the cut, so the answer is partial when len(s) > MaxInput; a caller that needs
// the whole text covered uses a streaming scanner.
const MaxInput = 64 << 10

// Match reports whether s looks like a credential and, when it does, the id
// of the gitleaks rule that matched, such as "github-pat". It reads at most
// the first [MaxInput] bytes of s and returns no input bytes, measured
// length or offset. Of several matching rules it names the first of those
// whose id lacks "generic", in gitleaks' file order, before the rest.
//
// Match is safe for concurrent use. The first call compiles the rules, which
// then stay in memory for the life of the process.
func Match(s string) (rule string, ok bool) {
	if len(s) > MaxInput {
		s = s[:MaxInput]
	}
	t := table()
	low := strings.ToLower(s)
	for i := range t.rules {
		r := &t.rules[i]
		if r.runs(low) && t.matches(r, s) {
			return r.id, true
		}
	}
	return "", false
}

type compiledRule struct {
	re          *regexp.Regexp
	id          string
	keywords    []string
	allowlists  []compiledAllowlist
	entropy     float64
	secretGroup int
}

type compiledAllowlist struct {
	re        *regexp.Regexp // nil when the allowlist has no regexes
	target    string
	stopwords []string
}

type compiled struct {
	global []compiledAllowlist
	rules  []compiledRule
}

// table compiles rules_gen.go once; a regex there that fails to compile is a
// generator bug the package's tests catch, so it panics.
var table = sync.OnceValue(func() *compiled {
	t := &compiled{global: compileAllowlists(globalAllowlist), rules: make([]compiledRule, len(rules))}
	for i, r := range rules {
		t.rules[i] = compiledRule{
			re:          regexp.MustCompile(r.regex),
			id:          r.id,
			keywords:    r.keywords,
			allowlists:  compileAllowlists(r.allowlists),
			entropy:     r.entropy,
			secretGroup: r.secretGroup,
		}
	}
	return t
})

// compileAllowlists joins each allowlist's regexes into one alternation, as
// gitleaks' joinRegexOr (config/utils.go) does, so a bare flag such as (?i)
// in one regex also applies to the regexes after it.
func compileAllowlists(as []allowlist) []compiledAllowlist {
	out := make([]compiledAllowlist, len(as))
	for i, a := range as {
		out[i] = compiledAllowlist{target: a.target, stopwords: a.stopwords}
		if len(a.regexes) > 0 {
			out[i].re = regexp.MustCompile("(?:" + strings.Join(a.regexes, "|") + ")")
		}
	}
	return out
}

// runs reports whether the lowercased input holds one of r's keywords; a
// rule with none always runs.
func (r *compiledRule) runs(low string) bool {
	if len(r.keywords) == 0 {
		return true
	}
	for _, k := range r.keywords {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

// matches reports whether any match of r in s survives the entropy and
// allowlist checks, as gitleaks' detectRule (detect/detect.go) decides them.
func (t *compiled) matches(r *compiledRule, s string) bool {
	for _, ix := range r.re.FindAllStringIndex(s, -1) {
		match := strings.Trim(s[ix[0]:ix[1]], "\n")
		secret := r.secret(match)
		if r.entropy != 0 && entropy(secret) <= r.entropy {
			continue
		}
		f := finding{s: s, start: ix[0], end: ix[0] + len(match), match: match, secret: secret}
		if !f.allowed(t.global) && !f.allowed(r.allowlists) {
			return true
		}
	}
	return false
}

// secret returns the part of match a rule judges: group secretGroup when
// set, else the first non-empty group, else match.
func (r *compiledRule) secret(match string) string {
	groups := r.re.FindStringSubmatch(match)
	if len(groups) < 2 {
		return match
	}
	if r.secretGroup > 0 {
		return groups[r.secretGroup]
	}
	for _, g := range groups[1:] {
		if g != "" {
			return g
		}
	}
	return match
}

// entropy is gitleaks' shannonEntropy (detect/utils.go), which counts runes
// but divides by the byte length.
func entropy(s string) float64 {
	if s == "" {
		return 0
	}
	counts := make(map[rune]int)
	for _, c := range s {
		counts[c]++
	}
	inv := 1.0 / float64(len(s))
	var e float64
	for _, n := range counts {
		f := float64(n) * inv
		e -= f * math.Log2(f)
	}
	return e
}

type finding struct {
	s, match, secret string
	start, end       int
}

func (f *finding) allowed(as []compiledAllowlist) bool {
	for i := range as {
		if as[i].holds(f) {
			return true
		}
	}
	return false
}

func (a *compiledAllowlist) holds(f *finding) bool {
	target := f.secret
	switch a.target {
	case targetMatch:
		target = f.match
	case targetLine:
		target = f.line()
	}
	if target != "" && a.re != nil && a.re.MatchString(target) {
		return true
	}
	if f.secret == "" {
		return false
	}
	low := strings.ToLower(f.secret)
	for _, w := range a.stopwords {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// line returns the text gitleaks' location (detect/location.go) records as a
// finding's line, quirks kept so a line allowlist answers as it does there:
// the span starts at the newline before the match, or at 0 for the first and
// the last line, and ends at the first newline at or after the match's end.
func (f *finding) line() string {
	s, start, end := f.s, f.start, f.end
	last := strings.LastIndexByte(s, '\n')
	if last < 0 {
		return s
	}
	if start >= last {
		to := end
		for to < len(s) && s[to] != '\n' && s[to] != '\r' {
			to++
		}
		return s[:to]
	}
	from := max(strings.LastIndexByte(s[:start+1], '\n'), 0)
	to := start + 1 + strings.IndexByte(s[start+1:], '\n')
	if end > 0 {
		if n := strings.IndexByte(s[end:], '\n'); n >= 0 {
			to = max(to, end+n)
		}
	}
	return s[from:max(to, end)]
}
