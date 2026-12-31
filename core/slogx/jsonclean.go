package slogx

import (
	"io"
	"log/slog"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// printableJSON writes each rune that does not print as its \u escape, as the text
// handler's quoting does, so a stranger's title cannot move the cursor of whoever reads
// the log or turn its direction. slog's JSONHandler writes one whole record at a time,
// and such a rune stands only inside a string there, where the escape reads back as the
// same rune.
type printableJSON struct{ w io.Writer }

// replaceJSON writes a duration as the text form does. slog's JSON has the bare number of
// nanoseconds, which no reader takes for a time.
func replaceJSON(groups []string, a slog.Attr) slog.Attr {
	a = replaceAttr(groups, a)
	if a.Value.Kind() == slog.KindDuration {
		a.Value = slog.StringValue(a.Value.Duration().String())
	}
	return a
}

func (p printableJSON) Write(b []byte) (int, error) {
	if n, err := p.w.Write(escapeUnprintable(b)); err != nil {
		return min(n, len(b)), err
	}
	return len(b), nil
}

func escapeUnprintable(b []byte) []byte {
	var out []byte
	done := 0 // b[:done] is in out
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		i += size
		if r < 0x7f || unicode.IsPrint(r) && (r != utf8.RuneError || size > 1) {
			continue // slog escapes the controls below 0x20, and the record's own line end stays
		}
		out = append(out, b[done:i-size]...)
		for _, unit := range utf16.AppendRune(nil, r) {
			out = append(out, '\\', 'u', hexDigit(unit>>12), hexDigit(unit>>8), hexDigit(unit>>4), hexDigit(unit))
		}
		done = i
	}
	if done == 0 {
		return b
	}
	return append(out, b[done:]...)
}

func hexDigit(unit uint16) byte { return "0123456789abcdef"[unit&0xf] }
