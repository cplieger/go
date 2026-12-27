package masked

import (
	"slices"
	"strings"
	"unicode"
)

// nameEnds are the words at whose end a name is a credential's, also run together
// with the word before: accesstoken, torrentpasskey.
var nameEnds = []string{"token", "password", "passphrase", "apikey", "passkey", "authkey"}

// nameWords are credentials as a whole last word only: bypass is none.
var nameWords = []string{"pass", "passwd", "authorization", "cookie", "credential", "credentials"}

// plainKeys are the words before "key" that make it no secret. After any other
// word it is one: STRIPE_KEY, X-Functions-Key.
var plainKeys = []string{
	"sort", "primary", "foreign", "partition", "cache", "map", "group", "lookup",
	"idempotency", "object", "row", "hash", "routing", "public",
}

// IsCredentialName reports whether the name of a header, a field, a variable or a
// query parameter says that its value is a credential, so that a program keeps the
// value out of a log. It judges the last word of the name: api_key, accessToken and
// Proxy-Authorization are, token_count, sort_key and a bare key are not. A word
// with "secret" in it counts anywhere. A number at the end does not matter.
//
// The name is judged as a person reads it: in any case, without the characters
// nobody sees, and with wide letters as plain ones. Decode %XX first. A name can
// hide what it holds, so a value in a type of its own, such as [Secret], is the
// stronger guard.
func IsCredentialName(name string) bool {
	words := nameParts(name)
	if len(words) == 0 {
		return false
	}
	if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, "secret") }) {
		return true
	}
	last := words[len(words)-1]
	if last == "key" {
		return len(words) > 1 && !slices.Contains(plainKeys, words[len(words)-2])
	}
	return slices.Contains(nameWords, last) ||
		slices.ContainsFunc(nameEnds, func(end string) bool { return strings.HasSuffix(last, end) })
}

// nameParts are the words of name in lowercase, split at -, _ and . and where the
// case changes, without a number at its end.
func nameParts(name string) []string {
	runes := []rune(strings.TrimRight(strings.Map(asRead, name), "0123456789-_. "))
	var words []string
	start := 0
	cut := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(string(runes[start:end])))
		}
		start = end
	}
	for i, r := range runes {
		switch {
		case r == '-' || r == '_' || r == '.' || r == ' ':
			cut(i)
			start = i + 1
		case unicode.IsUpper(r) && i > start && (!unicode.IsUpper(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])):
			cut(i) // accessToken, and APIKey before its last capital
		}
	}
	cut(len(runes))
	return words
}

// asRead drops what is not shown and turns a wide letter or sign into its plain one.
func asRead(r rune) rune {
	switch {
	case r >= '！' && r <= '～': // U+FF01 to U+FF5E, in the order of ASCII
		return r - '！' + '!'
	case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
		return -1
	}
	return r
}
