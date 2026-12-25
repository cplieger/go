// Package textsafe makes text from somebody else fit to show and to log:
// without characters that move the cursor, break the line or turn the
// direction of writing, not longer than wanted, and without secrets.
package textsafe

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Unsafe reports whether r does something other than show itself: control
// characters, line ends, and the marks that turn the direction of writing,
// with which "exe.jpg" can stand where "gpj.exe" is meant.
func Unsafe(r rune) bool {
	return r < 0x20 || r >= 0x7f && r < 0xa0 ||
		r == 0x061c || r == 0x200e || r == 0x200f ||
		r >= 0x2028 && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// Line returns s as one line of at most most bytes, with a space for each
// unsafe character and "..." at the end if something was cut off.
func Line(s string, most int) string {
	return cut(strings.Map(func(r rune) rune {
		if Unsafe(r) {
			return ' '
		}
		return r
	}, s), most)
}

// Text is Line for text of several lines: line ends stay.
func Text(s string, most int) string {
	return cut(strings.Map(func(r rune) rune {
		if Unsafe(r) && r != '\n' {
			return ' '
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n")), most)
}

func cut(s string, most int) string {
	const mark = "..."
	if len(s) <= most {
		return s
	}
	return Head(s, most-len(mark)) + Head(mark, most)
}

// Head returns the first most bytes of s at most, and no part of a character.
func Head(s string, most int) string {
	if len(s) <= most {
		return s
	}
	most = max(most, 0)
	for most > 0 && !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most]
}

// Tail returns the last most bytes of s at most, and no part of a character.
func Tail(s string, most int) string {
	if len(s) <= most {
		return s
	}
	from := len(s) - max(most, 0)
	for from < len(s) && !utf8.RuneStart(s[from]) {
		from++
	}
	return s[from:]
}

// Redact puts "[redacted]" where one of secrets stands in s, as it is or the
// way it is written in JSON or in an address, and also where only a line end or
// another character that [Line] makes a space keeps it from being one. Do it
// before anything is cut off, or half a secret stays.
func Redact(s string, secrets ...string) string {
	text, from := spaced(s)
	hidden := make([]bool, len(text))
	for _, secret := range secrets {
		quoted, _ := json.Marshal(secret) // a string always has a form
		for _, form := range []string{secret, string(quoted[1 : len(quoted)-1]), url.QueryEscape(secret), url.PathEscape(secret)} {
			form, _ = spaced(form)
			hide(hidden, text, form)
		}
	}
	var out strings.Builder
	for i := range hidden {
		switch {
		case !hidden[i]:
			out.WriteString(s[from[i]:from[i+1]])
		case i == 0 || !hidden[i-1]:
			out.WriteString("[redacted]")
		}
	}
	return out.String()
}

// hide marks form wherever it stands in text, also where two of them overlap.
func hide(hidden []bool, text, form string) {
	done := 0
	for at := 0; form != ""; at++ {
		next := strings.Index(text[at:], form)
		if next < 0 {
			return
		}
		at += next
		for done = max(done, at); done < at+len(form); done++ {
			hidden[done] = true
		}
	}
}

// spaced is s with a space for each unsafe character and each line end, and
// where in s each of its bytes comes from.
func spaced(s string) (text string, from []int) {
	var out strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if strings.HasPrefix(s[i:], "\r\n") {
			size = 2
		}
		if Unsafe(r) {
			out.WriteByte(' ')
			from = append(from, i)
		} else {
			out.WriteString(s[i : i+size])
			for n := range size {
				from = append(from, i+n)
			}
		}
		i += size
	}
	return out.String(), append(from, len(s))
}
