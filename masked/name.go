package masked

import (
	"slices"
	"strings"
	"unicode"
)

// nameEnds are the words at whose end a name is a credential's, also where it runs
// together or changes case in an odd place: accesstoken, passWord, API_KEYS.
var nameEnds = []string{
	"token", "password", "passwords", "passphrase", "passcode",
	"apikey", "apikeys", "passkey", "authkey", "accesskey", "privatekey", "rsskey", "sessionid", "sessid",
}

// nameWords are credentials as a whole last word only: bypass is none.
var nameWords = []string{
	"pass", "passwd", "authorization", "cookie", "credential", "credentials",
	"jwt", "psk", "sid", "sig", "signature",
}

// secondWords are credentials behind another word: MYSQL_PWD, but not PWD, which is
// a folder.
var secondWords = []string{"key", "pwd", "auth"}

// plainKeys are the words before "key" that make it no secret. After any other
// word it is one: STRIPE_KEY, X-Functions-Key.
var plainKeys = []string{
	"sort", "primary", "foreign", "partition", "cache", "map", "group", "lookup",
	"idempotency", "object", "row", "hash",
}

// IsCredentialName reports whether the name of a header, a field, a variable or a
// query parameter says that its value is a credential, so that a program keeps the
// value out of a log. It judges the last word of the name: api_key, accessToken and
// Proxy-Authorization are, token_count, sort_key and a bare key are not. A name
// with "secret" in it always is. A number at the end does not matter.
//
// The name is judged as a person reads it: in any case, without the characters
// nobody sees, and with wide letters as plain ones. Decode %XX first. A name can
// hide what it holds, so a value in a type of its own, such as [Secret], is the
// stronger guard.
func IsCredentialName(name string) bool {
	words := nameWordsOf(name)
	if len(words) == 0 {
		return false
	}
	joined, last := strings.Join(words, ""), words[len(words)-1]
	if strings.Contains(joined, "secret") || slices.Contains(nameWords, last) ||
		slices.ContainsFunc(nameEnds, func(end string) bool { return strings.HasSuffix(joined, end) }) {
		return true
	}
	return len(words) > 1 && slices.Contains(secondWords, last) &&
		(last != "key" || !slices.Contains(plainKeys, words[len(words)-2]))
}

// nameWordsOf are the words of name in lowercase, split at every sign and where the
// case changes, without a number at its end.
func nameWordsOf(name string) []string {
	runes := []rune(strings.TrimRightFunc(strings.Map(asRead, name), func(r rune) bool { return !unicode.IsLetter(r) }))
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
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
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
