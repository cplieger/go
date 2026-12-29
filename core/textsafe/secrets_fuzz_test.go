package textsafe_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/core/textsafe"
)

// FuzzSecrets writes a secret into a text as it is, as JSON writes it and as a URL does,
// and looks for it in what every function gives back.
func FuzzSecrets(f *testing.F) {
	f.Add("auth ", " ok", "pass word", 100)
	f.Add("a", "b", `q"\/<>&%+ é😀`, 12)
	f.Add("x\\", "\\y", `\\\`, 5)
	f.Add("[redacted]", "d]", "ted]d", 50)
	f.Add("", "", "\xff\x82", 3)
	f.Add("%2", "%25", "%25%", 9)
	f.Add("line\r", "\n", "a\nb\u202ec", 40)
	f.Fuzz(func(t *testing.T, before, after, secret string, n int) {
		if secret == "" || len(secret) > 200 || len(before)+len(after) > 2000 {
			return
		}
		cleaned := textsafe.SanitizeSingleLine(secret)
		forms := []string{secret, cleaned}
		for _, s := range forms {
			quoted, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			forms = append(forms, string(quoted[1:len(quoted)-1]), url.QueryEscape(s), url.PathEscape(s))
		}
		for _, form := range forms {
			text := before + form + after
			capped, cut := textsafe.SanitizeSingleLineCapped(text, n, "", secret)
			marked, _ := textsafe.SanitizeSingleLineCapped(text, n, "...", secret)
			if len(capped) > max(n, 0) || len(marked) > max(n, 0) {
				t.Fatalf("%q or %q is longer than %d", capped, marked, n)
			}
			whole := textsafe.SanitizeSingleLine(text, secret)
			if !cut && capped != whole {
				t.Fatalf("uncut %q, whole %q", capped, whole)
			}
			assertSafeLine(t, whole)
			for name, out := range map[string]string{
				"Sanitize": textsafe.Sanitize(text, secret), "SanitizeSingleLine": whole, "SanitizeSingleLineCapped": capped, "marked": marked,
				"CapBytes": textsafe.CapBytes(text, n, secret), "CapBytesTail": textsafe.CapBytesTail(text, n, secret),
			} {
				for _, form := range forms {
					if strings.Contains(out, form) {
						t.Fatalf("%s(%q) with the secret %q shows %q in %q", name, text, secret, form, out)
					}
				}
			}
		}
	})
}

// The work grows with the text times the secret, also where each character of the
// secret can stand for itself or begin an escape.
func TestSecrets_workIsBounded(t *testing.T) {
	secret, text := strings.Repeat(`\`, 200), strings.Repeat(`\`, 20_000)
	start := time.Now()
	if got := textsafe.SanitizeSingleLine(text, secret); got != "[redacted]" {
		t.Errorf("SanitizeSingleLine = %q", got)
	}
	if took := time.Since(start); took > 10*time.Second { // about 0.1 s here; the cube of it is hours
		t.Errorf("it took %v", took)
	}
}

// unsafeRune is the single-line policy written from its definition, with the
// standard library's bidi table.
func unsafeRune(r rune) bool {
	return r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f || r == '\u2028' || r == '\u2029' ||
		unicode.Is(unicode.Bidi_Control, r)
}

func assertSafeLine(t *testing.T, text string) {
	t.Helper()
	if !utf8.ValidString(text) || strings.ContainsFunc(text, unsafeRune) {
		t.Fatalf("%q is not one safe valid-UTF-8 line", text)
	}
}
