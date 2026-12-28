package textsafe

import (
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Marker is what a capped text ends in where it was cut. It is written as given and
// never cleaned: the caller's own program text, never untrusted input or a secret. It
// is a type of its own because it stands beside the secrets: a call that puts one in
// its place does not compile, while a constant such as "..." converts on its own.
type Marker string

// knownSecrets are the keys of one call, taken out of every text it writes. The zero
// value takes out nothing.
type knownSecrets struct {
	mark  string // stands in the place of a secret, and holds none of them
	list  []string
	reach int // the longest spelling of one of them
}

// longestForm is the longest spelling of one character: two \u escapes.
const longestForm = 12

func newSecrets(texts []string) (s knownSecrets) {
	for _, text := range texts {
		if text == "" {
			continue
		}
		s.list = append(s.list, text)
		s.reach = max(s.reach, utf8.RuneCountInString(text)*longestForm)
	}
	for _, mark := range []string{"[redacted]", "***"} {
		if s.mark = mark; s.find(mark) == nil {
			return s
		}
	}
	s.mark = ""
	return s
}

// passes bounds how often a text is read again, since a mark and its neighbours can
// spell a secret. A text that still holds one then is replaced whole.
const passes = 8

// head is at most the first n bytes of raw as clean gives them, and whether that is less
// than all of it. What a short mark took from a long secret is filled from behind it,
// for one secret, and beyond that it reads only as far as a secret there can end.
func (s *knownSecrets) head(raw string, n int, policy func(rune) rune) (text string, cut bool) {
	end := len(CapBytes(raw, min(n, len(raw))+s.reach))
	whole := s.clean(raw[:min(len(raw), end+s.reach)], 0, end, policy)
	text = CapBytes(whole, n)
	return text, end < len(raw) || len(text) < len(whole)
}

// tail is at most the last n bytes of raw, as head gives the first.
func (s *knownSecrets) tail(raw string, n int, policy func(rune) rune) string {
	near := min(n, len(raw)) + s.reach
	raw = CapBytesTail(raw, near+s.reach)
	return CapBytesTail(s.clean(raw, len(raw)-len(CapBytesTail(raw, near)), len(raw), policy), n)
}

// clean is text[from:to] with each rune as policy gives it and a mark in the place of
// each run of characters in which a secret can be read. The text around that part shows
// a secret whole that crosses its edge. A nil policy leaves every other byte as it is.
func (s *knownSecrets) clean(text string, from, to int, policy func(rune) rune) string {
	if len(s.list) == 0 {
		if policy == nil {
			return text[from:to]
		}
		return strings.Map(policy, text[from:to])
	}
	gone := make([]bool, len(text)) // the bytes of a secret, or of a mark
	hit := s.find(text)
	for range passes {
		for i := range hit {
			gone[i] = gone[i] || hit[i]
		}
		text, gone = s.write(text[from:to], gone[from:to], policy)
		from, to = 0, len(text)
		if hit = s.find(text); hit == nil {
			return text
		}
	}
	return s.mark
}

// write is text as clean gives it, with the bytes of its marks.
func (s *knownSecrets) write(text string, gone []bool, policy func(rune) rune) (out string, marks []bool) {
	var b strings.Builder
	b.Grow(len(text))
	marks = make([]bool, 0, len(text)+len(s.mark))
	add := func(part string, mark bool) {
		b.WriteString(part)
		for range len(part) {
			marks = append(marks, mark)
		}
	}
	marking := false
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		taken := slices.Contains(gone[i:i+size], true)
		switch {
		case taken && !marking:
			add(s.mark, true)
		case taken:
		case policy == nil:
			add(text[i:i+size], false)
		default:
			add(string(policy(r)), false)
		}
		marking = taken
		i += size
	}
	return b.String(), marks
}

// find flags each byte of text that lies in a spelling of a secret, or is nil for none.
func (s *knownSecrets) find(text string) (hit []bool) {
	if len(s.list) == 0 {
		return nil
	}
	flag := func(from, to int) {
		if hit == nil {
			hit = make([]bool, len(text))
		}
		for i := from; i < to; i++ {
			hit[i] = true
		}
	}
	plain := !strings.ContainsAny(text, `\%+`) && !strings.ContainsFunc(text, cleaningChanges)
	for _, secret := range s.list {
		if plain && !strings.ContainsFunc(secret, cleaningChanges) {
			asItIs(text, secret, flag)
		} else {
			spellings(text, charsOf(secret), flag)
		}
	}
	return hit
}

func cleaningChanges(r rune) bool { return mapSingleLine(r) != r || r == utf8.RuneError }

// asItIs calls found for each place of secret in a text that escapes nothing.
func asItIs(text, secret string, found func(from, to int)) {
	for from := 0; ; from++ {
		i := strings.Index(text[from:], secret)
		if i < 0 {
			return
		}
		from += i
		found(from, from+len(secret))
	}
}

// secretChar is a rune of a secret, or a single byte where the secret is no UTF-8.
type secretChar struct {
	text    string
	cleaned rune
}

func charsOf(secret string) []secretChar {
	chars := make([]secretChar, 0, len(secret))
	for secret != "" {
		char, size := utf8.DecodeRuneInString(secret)
		chars, secret = append(chars, secretChar{secret[:size], mapSingleLine(char)}), secret[size:]
	}
	return chars
}

// begun[i%len(begun)][n] is one more than the first place at which a spelling of the
// first n characters of a secret begins that ends at i, 0 for none.
type begun [longestForm + 1][]int

// spellings calls found for the longest spelling of a secret that ends at each place of
// text. Writers differ in what they escape, so each character may stand in any of its
// forms, and a backslash may stand for itself or begin an escape. The work grows with
// the length of text times that of the secret.
func spellings(text string, secret []secretChar, found func(from, to int)) {
	var b begun
	for i := range b {
		b[i] = make([]int, len(secret)+1)
	}
	edge := 0 // where the next rune of text begins
	for i := range len(text) + 1 {
		here := b[i%len(b)]
		if from := here[len(secret)]; from > 0 {
			found(from-1, i)
		}
		here[0] = i + 1
		b.step(secret, i, text[i:], i == edge)
		if i == edge {
			_, size := utf8.DecodeRuneInString(text[i:])
			edge += size
		}
		clear(here)
	}
}

// step takes each spelling that ends at i one character of the secret further into rest.
func (b *begun) step(secret []secretChar, i int, rest string, whole bool) {
	here := b[i%len(b)]
	raw, escaped := readings(rest, whole)
	for n, char := range secret {
		if here[n] == 0 {
			continue
		}
		for _, size := range [...]int{exactly(rest, char.text), raw.as(char), escaped.as(char)} {
			if size == 0 {
				continue
			}
			if next := &b[(i+size)%len(b)][n+1]; *next == 0 || here[n] < *next {
				*next = here[n]
			}
		}
	}
}

// exactly is the size of char where text begins with its very bytes, a single one also as
// a URL writes it: a secret that is no UTF-8 can end inside what reads as one rune.
func exactly(text, char string) int {
	if strings.HasPrefix(text, char) {
		return len(char)
	}
	if unit, ok := hexUnit(text, "%", 2); ok && len(char) == 1 && unit == rune(char[0]) {
		return 3
	}
	return 0
}

// reading is a character in one of the ways a text can be read, as cleaning makes it: the
// text may have been cleaned before it was escaped. A size of 0 is no reading.
type reading struct {
	cleaned rune
	size    int
}

// as is the size of r where it stands for char, else 0.
func (r reading) as(char secretChar) int {
	if r.cleaned == char.cleaned {
		return r.size
	}
	return 0
}

// readings are the character that text begins with, and the one that it begins with where
// a writer escaped it. whole says that text begins with a whole rune.
func readings(text string, whole bool) (raw, escaped reading) {
	if text == "" {
		return raw, escaped
	}
	if whole {
		char, size := utf8.DecodeRuneInString(text)
		raw = reading{mapSingleLine(char), size}
	}
	char, size := unescape(text)
	return raw, reading{mapSingleLine(char), size}
}

// jsonShort are JSON's escapes of one letter.
var jsonShort = map[byte]rune{
	'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t',
}

// unescape reads the escape that text begins with, JSON's or a URL's.
func unescape(text string) (char rune, size int) {
	switch {
	case text[0] == '+':
		return ' ', 1
	case text[0] == '%':
		return unescapeURL(text)
	case text[0] == '\\' && len(text) > 1:
		if text[1] == 'u' {
			return unescapeUnicode(text)
		}
		if char, ok := jsonShort[text[1]]; ok {
			return char, 2
		}
	}
	return 0, 0
}

func unescapeURL(text string) (char rune, size int) {
	var encoded []byte
	for len(encoded) < utf8.UTFMax && len(text) > 2 && text[0] == '%' {
		unit, err := hex.DecodeString(text[1:3])
		if err != nil {
			break
		}
		encoded, text = append(encoded, unit...), text[3:]
	}
	char, size = utf8.DecodeRune(encoded)
	return char, size * 3
}

func unescapeUnicode(text string) (char rune, size int) {
	unit, ok := hexUnit(text, `\u`, 4)
	if !ok {
		return 0, 0
	}
	if !utf16.IsSurrogate(unit) {
		return unit, 6
	}
	low, _ := hexUnit(text[6:], `\u`, 4)
	if char = utf16.DecodeRune(unit, low); char != utf8.RuneError {
		return char, 12
	}
	return utf8.RuneError, 6
}

// hexUnit is the number in the hex digits behind lead at the start of text.
func hexUnit(text, lead string, digits int) (unit rune, ok bool) {
	rest, ok := strings.CutPrefix(text, lead)
	if !ok || len(rest) < digits {
		return 0, false
	}
	v, err := strconv.ParseUint(rest[:digits], 16, 16)
	return rune(v), err == nil
}
