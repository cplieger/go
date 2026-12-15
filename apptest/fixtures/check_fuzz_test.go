package fixtures_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cplieger/go/apptest/fixtures"
)

// FuzzScan_escapesHideNothing holds the check to one reading of a JSON
// string however it is escaped: the same text written plainly and written
// as one \u escape per character gives the same rules, in the same order.
func FuzzScan_escapesHideNothing(f *testing.F) {
	f.Add("send token=synthetic here", "token=")
	f.Add("https://example.invalid/x", "://")
	f.Add("a \"quoted\" \\ back\\slash", `" \`)
	f.Add("key \U0001F511 above U+FFFF", "\U0001F511")
	f.Add("tab\tand\nnewline", "\tand\n")
	f.Fuzz(func(t *testing.T, text, marker string) {
		if marker == "" || !utf8.ValidString(marker) {
			return
		}
		p := fixtures.Policy{Markers: []string{marker}}
		plain, escaped := rules(t, p, plainString(t, text)), rules(t, p, escapedString(text))
		if !slices.Equal(plain, escaped) {
			t.Fatalf("rules over the escaped string = %q, want %q as over the plain one", escaped, plain)
		}
	})
}

func rules(t *testing.T, p fixtures.Policy, str []byte) []string {
	t.Helper()
	body := append(append([]byte(`{"note":`), str...), '}')
	file := answerFile(t, map[string][]string{"Content-Type": {"application/json"}}, string(body))
	got, err := fixtures.Scan(fstest.MapFS{"a.json": {Data: file}}, p)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	out := make([]string, len(got))
	for i, g := range got {
		out[i] = g.Rule
	}
	return out
}

// plainString is text as encoding/json writes it, escaping only what JSON
// requires.
func plainString(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(text); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// escapedString is text with every character a \u escape, a character
// above U+FFFF a surrogate pair; an invalid byte reads as U+FFFD, as
// encoding/json writes it.
func escapedString(text string) []byte {
	b := []byte{'"'}
	for _, r := range text {
		for _, u := range utf16.Encode([]rune{r}) {
			b = fmt.Appendf(b, `\u%04x`, u)
		}
	}
	return append(b, '"')
}
