package slogx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestJSONLineShowsNothingATerminalObeys(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"an escape sequence of one byte": "a\u009b2Jb",
		"DEL":                            "a\u007fb",
		"right to left":                  "a\u202eb",
		"a mark of direction":            "a\u200fb",
		"a zero-width space":             "a\u200bb",
		"a line separator":               "a\u2028b",
		"a private plane":                "a\U000F0000b",
		"a tag letter":                   "a\U000E0041b",
		"letters that print":             "字幕 café 🎬 \"quoted\" \\ back",
		"several":                        "\u202e\u202dx\u0085",
	} {
		var buf bytes.Buffer
		h, _, _ := NewHandler(Options{Output: &buf, Format: JSON})
		slog.New(h).Info(in, "k"+in, in, slog.Group("g", "v", in))
		line := buf.String()
		if strings.ContainsFunc(strings.TrimSuffix(line, "\n"), func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("%s: the line holds a character that does not print: %q", name, line)
		}
		var back map[string]any
		if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
			t.Fatalf("%s: %v in %q", name, err, line)
		}
		group, _ := back["g"].(map[string]any)
		if back["msg"] != in || back["k"+in] != in || group["v"] != in {
			t.Errorf("%s: reads back as %q", name, back)
		}
		if name == "letters that print" && !strings.Contains(line, "字幕 café 🎬") {
			t.Errorf("letters that print were escaped: %q", line)
		}
	}
}

// brokenWriter takes n bytes and fails.
type brokenWriter struct{ n int }

func (w brokenWriter) Write([]byte) (int, error) { return w.n, io.ErrClosedPipe }

func TestPrintableJSON_keepsTheWritersError(t *testing.T) {
	t.Parallel()
	in := []byte("\"\u202e\"")
	if n, err := (printableJSON{brokenWriter{n: 100}}).Write(in); !errors.Is(err, io.ErrClosedPipe) || n > len(in) {
		t.Errorf("Write = %d, %v; want the writer's error and at most %d bytes", n, err, len(in))
	}
	if n, err := (printableJSON{io.Discard}).Write(in); err != nil || n != len(in) {
		t.Errorf("Write = %d, %v; want all %d bytes of the record", n, err, len(in))
	}
}

func FuzzPrintableJSON_readsBackTheSame(f *testing.F) {
	for _, s := range []string{"", "plain", "a\u202eb", "\xff\x9b", "\U0010FFFF", "\\u202e", "\ufffd", "\ufeff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var buf bytes.Buffer
		h, _, _ := NewHandler(Options{Output: &buf, Format: JSON})
		slog.New(h).Info("m", "k", s)
		var back struct{ K string }
		if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
			t.Fatalf("%q does not read back: %v", buf.String(), err)
		}
		if want := strings.ToValidUTF8(s, "\ufffd"); utf8.ValidString(s) && back.K != want {
			t.Errorf("%q reads back as %q", s, back.K)
		}
		if strings.Count(buf.String(), "\n") != 1 || strings.ContainsFunc(strings.TrimSuffix(buf.String(), "\n"), func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("the line for %q is %q", s, buf.String())
		}
	})
}
