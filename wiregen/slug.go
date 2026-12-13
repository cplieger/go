package wiregen

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// slug is a heading's base anchor as lychee 0.24.2's HeadingIdGenerator
// computes it (into_kebab_case), the rule cplieger/ci's link check applies:
// https://github.com/lycheeverse/lychee/blob/lychee-v0.24.2/lychee-lib/src/extract/markdown.rs
// Rust's char::is_alphanumeric is Alphabetic (L, Nl, Other_Alphabetic) or
// Numeric (N).
func slug(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		switch {
		case r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r):
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('-')
		}
	}
	return b.String()
}

// slugDisagreement answers the first rune of text on which lychee's slug and
// GitHub's (github-slugger: it keeps letters, marks, numbers and connector
// punctuation, and turns only U+0020 into -) differ, or on which Go's
// strings.ToLower lacks the full lower-casing Rust and JavaScript apply
// (U+0130, a U+03A3 in Final_Sigma context), with the fix to name.
func slugDisagreement(text string) (r rune, fix string, ok bool) {
	for i, r := range text {
		switch {
		case unicode.Is(unicode.M, r):
			return r, "write the composed form", true
		case r == '\u0130', r == '\u03A3' && finalSigma(text, i):
			return r, "write the letter in lower case", true
		case unicode.Is(unicode.Pc, r) && r != '_',
			unicode.IsSpace(r) && r != ' ',
			!unicode.IsLetter(r) && !unicode.IsNumber(r) && unicode.Is(unicode.Other_Alphabetic, r):
			return r, "drop the rune", true
		}
	}
	return 0, "", false
}

// finalSigma reports whether the U+03A3 at byte i of s is in the
// Final_Sigma context of the Unicode Standard, section 3.13, where full
// lower-casing gives U+03C2 and strings.ToLower gives U+03C3.
func finalSigma(s string, i int) bool {
	before, _ := utf8.DecodeLastRuneInString(strings.TrimRightFunc(s[:i], caseIgnorable))
	after, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(s[i+utf8.RuneLen('\u03A3'):], caseIgnorable))
	return cased(before) && !cased(after)
}

// caseIgnorable is Unicode's Case_Ignorable (DerivedCoreProperties.txt): Mn,
// Me, Cf, Lm, Sk and Word_Break MidLetter, MidNumLet and Single_Quote, for
// which Go's unicode package has no table.
func caseIgnorable(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk) ||
		strings.ContainsRune("'.:\u00b7\u0387\u055f\u05f4\u2018\u2019\u2024\u2027\ufe13\ufe52\ufe55\uff07\uff0e\uff1a", r)
}

// cased is Unicode's Cased (DerivedCoreProperties.txt).
func cased(r rune) bool {
	return unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Other_Lowercase, unicode.Other_Uppercase)
}

// pageHeading is one heading of the Markdown page, in page order. who names
// the description field an app wrote a prose heading in, and is empty for a
// generated heading; anchor is the logical anchor a generated heading carries.
type pageHeading struct {
	text, who, anchor string
}

func (h pageHeading) String() string {
	if h.who != "" {
		return fmt.Sprintf("the heading %q of %s", h.text, h.who)
	}
	return fmt.Sprintf("the generated heading %q", h.text)
}

// slugHeadings answers each heading's anchor on the Markdown page, lychee's
// base slug with its repeat counter. It refuses a base slug another heading
// has unless both are prose, so a logical anchor lands on its own heading;
// a base slug <s>-<n> where s is another's, since github-slugger's counter
// skips a taken slug and lychee's does not; and a slugDisagreement rune.
func slugHeadings(hs []pageHeading) ([]string, error) {
	bases := make([]string, len(hs))
	first := map[string]int{}
	for i, h := range hs {
		bases[i] = slug(h.text)
		if err := checkHeading(hs, i, bases[i], first); err != nil {
			return nil, err
		}
	}
	for i, b := range bases {
		s, n, ok := strings.CutLast(b, "-")
		if _, err := strconv.ParseUint(n, 10, 64); !ok || err != nil {
			continue
		}
		if j, taken := first[s]; taken {
			return nil, fmt.Errorf("wiregen: %s gives the anchor %s, which lychee and GitHub give a repeat of %s; rename it", hs[i], b, hs[j])
		}
	}
	ids := make([]string, len(hs))
	count := map[string]int{}
	for i, b := range bases {
		ids[i] = b
		if n := count[b]; n > 0 {
			ids[i] = b + "-" + strconv.Itoa(n)
		}
		count[b]++
	}
	return ids, nil
}

// checkHeading holds heading i, whose base slug is base, to the rune rule
// and records its base in first unless an earlier heading holds it.
func checkHeading(hs []pageHeading, i int, base string, first map[string]int) error {
	h := hs[i]
	if r, fix, ok := slugDisagreement(h.text); ok {
		return fmt.Errorf("wiregen: %s gives an anchor that differs on GitHub at rune U+%04X; %s", h, r, fix)
	}
	j, seen := first[base]
	if !seen {
		first[base] = i
		return nil
	}
	if h.who != "" && hs[j].who != "" {
		return nil
	}
	subject, other := h, hs[j]
	if h.who == "" && other.who != "" {
		subject, other = other, h
	}
	return fmt.Errorf("wiregen: %s gives the anchor %s, which %s also gives; rename it", subject, base, other)
}
