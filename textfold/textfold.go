// Package textfold writes a text without case and accents, so that a search for
// "pokemon" finds "Pokémon".
package textfold

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// typedAs are the characters that Unicode does not take apart, as people type them who
// have no key for them.
var typedAs = map[rune]string{
	'ß': "ss", 'æ': "ae", 'œ': "oe", 'þ': "th", 'ø': "o", 'ł': "l", 'đ': "d", 'ð': "d", 'ħ': "h", 'ŧ': "t", '×': "x",
	'−': "-", '⁄': "/", '∕': "/", '〜': "~", '“': `"`, '”': `"`, '„': `"`, '‟': `"`, '«': `"`, '»': `"`, '〝': `"`, '〞': `"`, '〟': `"`, '״': `"`,
}

// apostrophes are the signs that stand for one in titles.
const apostrophes = "'‘’‛ʼʻ′׳`"

var asciiApostrophes = strings.NewReplacer("'", "", "`", "")

// Fold is s as a search compares it. Two texts that differ only in the following have
// the same fold, and a word stands in a text when its fold stands in the text's fold:
//
//   - Case, and every form of the Greek sigma.
//   - Marks that people leave out when they type: accents on Latin and Greek letters,
//     the vowel signs of Hebrew and Arabic, and in Russian the stress and the dots of
//     "ё". Every other mark makes another letter, such as "が" of "か" and "й" of "и",
//     and stays.
//   - A character that few keyboards have and the ones it is typed as: "ß" is "ss", "æ"
//     is "ae", "œ" is "oe", "þ" is "th", "ø" is "o", "ł" is "l", "đ" and "ð" are "d",
//     "ħ" is "h", "ŧ" is "t", and the "×" in "SPY×FAMILY" is "x". Every dash is "-",
//     every double quotation mark is `"`, and the Japanese wave dash is "~".
//   - Wide, narrow, joined and raised forms of a character: "Ｆ" is "f", "ﬁ" is "fi",
//     "½" is "1/2".
//   - An apostrophe, which nobody types in a search: "oceans" finds "Ocean's Eleven".
//   - Characters that nobody sees, such as a soft hyphen or a sign of direction.
//
// Every other sign stays. What is no UTF-8 becomes U+FFFD. The fold of a fold is itself.
// An apostrophe alone folds to "", which stands in every text: search for nothing then.
//
// An app may keep a fold beside the text. These rules stay as they are for this major
// version. The tables behind them come with Go and golang.org/x/text: for a character
// that was new when it was folded, and in rare cases for another one that Unicode
// corrects, a later fold can differ until the text is folded anew.
func Fold(s string) string {
	if strings.IndexFunc(s, changes) < 0 {
		return s
	}
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return strings.ToLower(asciiApostrophes.Replace(s)) // most texts, and no table for them
	}
	s = norm.NFD.String(strings.ToValidUTF8(s, "\ufffd"))
	s = strings.ReplaceAll(s, "´", "'") // of which NFKD makes a space and a mark
	var b strings.Builder
	b.Grow(len(s))
	var base rune // the last character that is no mark
	for _, r := range norm.NFKD.String(s) {
		switch {
		case unseen(r) || strings.ContainsRune(apostrophes, r): // a mark behind it is one of the character before
		case unicode.Is(unicode.M, r):
			if !leftOut(r, base) {
				b.WriteRune(r)
			}
		default:
			r = unicode.ToLower(unicode.ToUpper(r)) // by way of the capital, which "ς" and "σ" share
			typed, ok := typedAs[r]
			switch {
			case ok:
			case unicode.Is(unicode.Pd, r):
				typed = "-"
			default:
				typed = string(r)
			}
			b.WriteString(typed)
			base, _ = utf8.DecodeLastRuneInString(typed)
		}
	}
	return norm.NFC.String(b.String())
}

// changes reports whether a text with r in it can have another fold. Every other
// character of ASCII folds to itself.
func changes(r rune) bool { return r >= utf8.RuneSelf || 'A' <= r && r <= 'Z' || r == '\'' || r == '`' }

// unseen reports whether r only tells a program how to draw or join what is around it.
func unseen(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Variation_Selector) || r == '\u034f'
}

// leftOut reports whether people type base without the mark r and mean the same.
func leftOut(r, base rune) bool {
	switch {
	case unicode.In(base, unicode.Latin, unicode.Greek, unicode.Hebrew):
		return true
	case unicode.Is(unicode.Arabic, base):
		return '\u064b' <= r && r <= '\u0652' || r == '\u0670' // not the hamza, which makes a letter
	case base == 'г' || base == 'к':
		return false // ѓ and ќ are letters
	case unicode.Is(unicode.Cyrillic, base):
		return r == '\u0301' || base == 'е' && r == '\u0308'
	}
	return false
}
