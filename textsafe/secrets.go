package textsafe

import (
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
	list  []secret
	reach int // the longest spelling of one of them
}

type secret struct {
	text  string
	chars []string // text in runes, or single bytes where it is no UTF-8
}

// longestForm is the longest spelling of one character: two \u escapes.
const longestForm = 12

func newSecrets(texts []string) (s knownSecrets) {
	for _, text := range texts {
		if text == "" || slices.ContainsFunc(s.list, func(k secret) bool { return k.text == text }) {
			continue
		}
		k := secret{text: text}
		for rest := text; rest != ""; {
			_, size := utf8.DecodeRuneInString(rest)
			k.chars, rest = append(k.chars, rest[:size]), rest[size:]
		}
		s.list = append(s.list, k)
		s.reach = max(s.reach, len(k.chars)*longestForm)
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

// clean is text[:end] with each rune as policy gives it and a mark in the place of each
// run of characters in which a secret can be read. text goes on behind end so that a
// secret is seen whole. A nil policy leaves every other byte as it is.
func (s *knownSecrets) clean(text string, end int, policy func(rune) rune) string {
	if len(s.list) == 0 {
		if policy == nil {
			return text[:end]
		}
		return strings.Map(policy, text[:end])
	}
	gone := make([]bool, len(text)) // the bytes of a secret, or of a mark
	hit := s.find(text)
	for range passes {
		for i := range hit {
			gone[i] = gone[i] || hit[i]
		}
		text, gone = s.write(text[:end], gone, policy)
		end = len(text)
		if hit = s.find(text); hit == nil {
			return text
		}
	}
	return s.mark
}

// write is text as clean gives it, with the bytes of its marks.
func (s *knownSecrets) write(text string, gone []bool, policy func(rune) rune) (out string, marks []bool) {
	var b strings.Builder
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
	flag := func(from, to int) {
		if hit == nil {
			hit = make([]bool, len(text))
		}
		for i := from; i < to; i++ {
			hit[i] = true
		}
	}
	plain := !strings.ContainsAny(text, `\%+`) && !strings.ContainsFunc(text, cleaningChanges)
	for _, k := range s.list {
		if plain && !strings.ContainsFunc(k.text, cleaningChanges) {
			k.asItIs(text, flag)
		} else {
			k.spellings(text, flag)
		}
	}
	return hit
}

func cleaningChanges(r rune) bool { return mapSingleLine(r) != r || r == utf8.RuneError }

// asItIs calls found for each place of k in a text that escapes nothing.
func (k *secret) asItIs(text string, found func(from, to int)) {
	for from := 0; ; from++ {
		i := strings.Index(text[from:], k.text)
		if i < 0 {
			return
		}
		from += i
		found(from, from+len(k.text))
	}
}

// begun[i%len(begun)][n] is one more than the first place at which a spelling of the
// first n characters of a secret begins that ends at i, 0 for none.
type begun [longestForm + 1][]int

// spellings calls found for the longest spelling of k that ends at each place of text.
// Writers differ in what they escape, so each character may stand in any of its forms,
// and a backslash may stand for itself or begin an escape. The work grows with the
// length of text times that of k.
func (k *secret) spellings(text string, found func(from, to int)) {
	var b begun
	for i := range b {
		b[i] = make([]int, len(k.chars)+1)
	}
	edge := 0 // where the next rune of text begins
	for i := range len(text) + 1 {
		here := b[i%len(b)]
		if from := here[len(k.chars)]; from > 0 {
			found(from-1, i)
		}
		here[0] = i + 1
		k.step(&b, i, text[i:], i == edge)
		if i == edge {
			_, size := utf8.DecodeRuneInString(text[i:])
			edge += size
		}
		clear(here)
	}
}

// step takes each spelling that ends at i one character of k further into rest.
func (k *secret) step(b *begun, i int, rest string, whole bool) {
	here := b[i%len(b)]
	for n, char := range k.chars {
		if here[n] == 0 {
			continue
		}
		for _, size := range forms(rest, char, whole) {
			if size == 0 {
				continue
			}
			if next := &b[(i+size)%len(b)][n+1]; *next == 0 || here[n] < *next {
				*next = here[n]
			}
		}
	}
}

// shortEscapes are JSON's two-character escapes and a query's plus for a space.
var shortEscapes = map[string]string{
	`"`: `\"`, `\`: `\\`, "/": `\/`, "\b": `\b`, "\f": `\f`, "\n": `\n`, "\r": `\r`, "\t": `\t`, " ": "+",
}

// forms are the lengths of the forms of char that text begins with, 0 for a form it does
// not begin with: as it is, short, in JSON's \u escapes, percent-encoded, and as cleaning
// makes it, whether that was done before or comes later. whole says that text begins
// with a whole rune.
func forms(text, char string, whole bool) (sizes [5]int) {
	if text == "" {
		return sizes
	}
	if strings.HasPrefix(text, char) {
		sizes[0] = len(char)
	}
	if short := shortEscapes[char]; short != "" && strings.HasPrefix(text, short) {
		sizes[1] = len(short)
	}
	want, _ := utf8.DecodeRuneInString(char)
	sizes[2] = hexLen(text, `\u`, 4, utf16.AppendRune(nil, want))
	sizes[3] = hexLen(text, "%", 2, []byte(char))
	if got, size := utf8.DecodeRuneInString(text); whole && mapSingleLine(want) == mapSingleLine(got) {
		sizes[4] = size
	}
	return sizes
}

// hexLen is the length of units at the start of text, each as lead and its hex digits, 0
// where text does not begin with them.
func hexLen[T byte | uint16](text, lead string, digits int, units []T) int {
	n := 0
	for _, unit := range units {
		rest, ok := strings.CutPrefix(text[n:], lead)
		if !ok || len(rest) < digits {
			return 0
		}
		if v, err := strconv.ParseUint(rest[:digits], 16, 16); err != nil || v != uint64(unit) {
			return 0
		}
		n += len(lead) + digits
	}
	return n
}
