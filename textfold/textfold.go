// Package textfold writes a text without case and accents, so that a search for
// "pokemon" finds "Pokémon".
package textfold

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Fold is s as a search compares it. Two texts that differ only in the following have
// the same fold, and a word stands in a text when its fold stands in the text's fold:
//
//   - Case, with "ß" as "ss" and every form of the Greek sigma as one.
//   - Accents and other marks on Latin and Greek letters. In every other script a mark
//     makes another letter, such as "が" of "か" and "й" of "и", so it stays. A letter
//     that has no mark but a form of its own, such as "ø", "ł" or "đ", stays too.
//   - Wide, narrow, joined and raised forms of a character, such as "Ｆ" and "ﬁ".
//   - An apostrophe, which nobody types in a search: "oceans" finds "Ocean's Eleven".
//
// Every other sign stays. What is no UTF-8 becomes U+FFFD. The fold of a fold is itself.
//
// An app may keep a fold beside the text. For characters that Unicode has today it stays
// the same in every later version of this package. Only text with characters that were
// unknown when it was folded can fold differently later.
func Fold(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return r >= utf8.RuneSelf || r == '\'' || 'A' <= r && r <= 'Z' }) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	plain := false // the letter before is one whose marks go
	for _, r := range norm.NFKD.String(strings.ToValidUTF8(s, "\ufffd")) {
		switch {
		case strings.ContainsRune("'‘’ʼ", r): // a mark behind it is one of the letter before
		case unicode.Is(unicode.Mn, r):
			if !plain {
				b.WriteRune(r)
			}
		case r == 'ß' || r == 'ẞ':
			b.WriteString("ss")
			plain = true
		default:
			b.WriteRune(unicode.ToLower(unicode.ToUpper(r))) // by way of the capital, which "ς" and "σ" share
			plain = unicode.In(r, unicode.Latin, unicode.Greek)
		}
	}
	return norm.NFC.String(b.String())
}
