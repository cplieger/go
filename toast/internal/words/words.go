// Package words renders toast's words: {slot} templates, facts sanitized
// and clipped on a rune boundary, times in a reader's zone and language,
// and the list joins a fold's or digest's slots use. It declares its own
// input types so it does not import toast.
package words

import (
	"unicode/utf8"

	"github.com/cplieger/go/core/textsafe"
)

// The runtime caps, in runes.
const (
	TitleCap         = 60
	BodyCap          = 160
	ActionCap        = 16
	FallbackTitleCap = 40
	FallbackBodyCap  = 60
	LateCap          = 40
)

// Ellipsis marks a clipped text; it counts inside the cap.
const Ellipsis = "…"

// Clip makes s safe for a single-line sink and cuts it to at most n runes,
// the last of them Ellipsis when anything was cut. A non-positive n answers
// "".
func Clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	// n runes never take more than UTFMax*n bytes, so the byte cap bounds the
	// work without ever cutting below n runes.
	text, cut := textsafe.SanitizeSingleLineCapped(s, utf8.UTFMax*n, "")
	if !cut && utf8.RuneCountInString(text) <= n {
		return text
	}
	end, count := len(text), 0
	for i := range text {
		if count == n-1 {
			end = i
			break
		}
		count++
	}
	return text[:end] + Ellipsis
}
