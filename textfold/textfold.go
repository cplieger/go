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
	'×': "x", 'ß': "ss", 'æ': "ae", 'œ': "oe", 'þ': "th", 'ø': "o", 'ł': "l", 'đ': "d", 'ð': "d", 'ħ': "h", 'ŧ': "t",
}

// Fold is s as a search compares it. Two texts that differ only in the following have
// the same fold, and a word stands in a text when its fold stands in the text's fold:
//
//   - Case, and every form of the Greek sigma.
//   - Accents and other marks on Latin and Greek letters. In every other script a mark
//     makes another letter, such as "が" of "か" and "й" of "и", so it stays. Only the
//     Russian "ё" is "е", as people type it.
//   - A Latin letter that few keyboards have and the ones it is typed as: "ß" is "ss",
//     "æ" is "ae", "œ" is "oe", "þ" is "th", "ø" is "o", "ł" is "l", "đ" and "ð" are "d",
//     "ħ" is "h" and "ŧ" is "t". So is the sign in "SPY×FAMILY" an "x".
//   - Wide, narrow, joined and raised forms of a character, such as "Ｆ" and "ﬁ".
//   - An apostrophe, which nobody types in a search: "oceans" finds "Ocean's Eleven".
//
// Every other sign stays. What is no UTF-8 becomes U+FFFD. The fold of a fold is itself.
//
// An app may keep a fold beside the text. These rules stay as they are for this major
// version. The tables behind them are those of the Go version the app is built with:
// for a character that was new when it was folded, and in rare cases for another one
// that Unicode corrects, a later fold can differ until the text is folded anew.
func Fold(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return r >= utf8.RuneSelf || r == '\'' || 'A' <= r && r <= 'Z' }) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	var base rune  // the last character that is no mark
	plain := false // its marks go
	for _, r := range norm.NFKD.String(strings.ToValidUTF8(s, "\ufffd")) {
		switch {
		case strings.ContainsRune("'‘’ʼ", r): // a mark behind it is one of the letter before
		case unicode.Is(unicode.M, r):
			if !plain && (base != 'е' || r != '\u0308') {
				b.WriteRune(r)
			}
		default:
			base = unicode.ToLower(unicode.ToUpper(r)) // by way of the capital, which "ς" and "σ" share
			typed := typedAs[base]
			plain = typed != "" || unicode.In(base, unicode.Latin, unicode.Greek)
			if typed != "" {
				b.WriteString(typed)
			} else {
				b.WriteRune(base)
			}
		}
	}
	return norm.NFC.String(b.String())
}
