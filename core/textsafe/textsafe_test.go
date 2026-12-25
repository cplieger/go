package textsafe

import (
	"testing"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	for _, tt := range []struct{ name, got, want string }{
		{"plain", Line("Shōgun é", 99), "Shōgun é"},
		{"control characters", Line("a\x1b[31mb\x00c\u0085d\x7f", 99), "a [31mb c d "},
		{"line ends", Line("a\r\nb\u2028c", 99), "a  b c"},
		{"direction", Line("a\u202egpj.exe\u2066", 99), "a gpj.exe "},
		{"cut", Line("0123456789", 8), "01234..."},
		{"cut before a character", Line("ééééé", 8), "éé..."},
		{"just fits", Line("0123456789", 10), "0123456789"},
		{"room for the mark only", Line("0123456789", 2), ".."},
		{"no room", Line("0123456789", 0), ""},
		{"several lines", Text("a\r\nb\rc\td\n", 99), "a\nb c d\n"},
		{"several lines, cut", Text("ab\ncd", 4), "a..."},
		{"broken text", Line("a\xffb", 99), "a\uFFFDb"},
		{"head", Head("aéb", 2), "a"},
		{"head, all", Head("aéb", 9), "aéb"},
		{"head, none", Head("aéb", -1), ""},
		{"tail", Tail("aéb", 2), "b"},
		{"tail, all", Tail("aéb", 9), "aéb"},
		{"tail, none", Tail("aéb", -1), ""},
		{"secrets", Redact("key=abc&long=abcdef&x=", "abc", "", "abcdef"), "key=[redacted]&long=[redacted]&x="},
		{"a secret in JSON", Redact(`{"key": "a\"b\\c\u0026d"}`, `a"b\c&d`), `{"key": "[redacted]"}`},
		{"a secret in an address", Redact("/x/a+b%2Fc%20d?k=a%2Bb%2Fc+d", "a+b/c d"), "/x/[redacted]?k=[redacted]"},
		{"a secret over two lines", Line(Redact("for correct horse\nbattery staple!", "correct horse battery staple"), 99), "for [redacted]!"},
		{"a secret over two lines of Windows", Redact("a\r\nb c\r\n", "a b"), "[redacted] c\r\n"},
		{"a secret with a line end", Redact("a:x y:b\xff\r\u202e", "x\ty"), "a:[redacted]:b\xff\r\u202e"},
		{"secrets in each other", Redact("1abcdef2 aaaa3", "abcd", "cdef", "aaa"), "1[redacted]2 [redacted]3"},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, tt.got, tt.want)
		}
	}
}

func FuzzLine(f *testing.F) {
	f.Add("a\x1b\u202eé", 3)
	f.Fuzz(func(t *testing.T, s string, most int) {
		most %= 100
		for _, got := range []string{Line(s, most), Text(s, most)} {
			if len(got) > max(most, 0) || !utf8.ValidString(got) {
				t.Errorf("%q of at most %d became %q", s, most, got)
			}
			for _, r := range got {
				if Unsafe(r) && r != '\n' {
					t.Errorf("%q kept %U", s, r)
				}
			}
		}
	})
}
