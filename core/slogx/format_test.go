package slogx

import (
	"strings"
	"testing"
)

func TestParseFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw string
		want      Format
		ok        bool
	}{
		{name: "not set", raw: "", want: JSON, ok: true},
		{name: "blank", raw: "   ", want: JSON, ok: true},
		{name: "text", raw: "text", want: Text, ok: true},
		{name: "json", raw: "json", want: JSON, ok: true},
		{name: "mixed case", raw: "Text", want: Text, ok: true},
		{name: "space around it", raw: "  text  ", want: Text, ok: true},
		{name: "another word", raw: "logfmt", want: JSON},
		{name: "a part of a word", raw: "tex", want: JSON},
		{name: "more than a word", raw: "texts", want: JSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := ParseFormat(tc.raw); got != tc.want || ok != tc.ok {
				t.Errorf("ParseFormat(%q) = %v, %v, want %v, %v", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestFormat_asText(t *testing.T) {
	t.Parallel()
	for f, want := range map[Format]string{Text: "text", JSON: "json"} {
		text, err := f.MarshalText()
		if err != nil || string(text) != want || f.String() != want {
			t.Errorf("%d: MarshalText %q (%v), String %q, want %q", int(f), text, err, f, want)
		}
		var back Format = 7
		if err := back.UnmarshalText(text); err != nil || back != f {
			t.Errorf("UnmarshalText(%q) = %v (%v), want %v", text, back, err, f)
		}
	}
	var loud Format
	if err := loud.UnmarshalText([]byte(" TEXT ")); err != nil || loud != Text {
		t.Errorf("UnmarshalText is stricter than ParseFormat: %v (%v)", loud, err)
	}
	for _, f := range []Format{-1, 2} {
		if _, err := f.MarshalText(); err == nil {
			t.Errorf("MarshalText of %v gives no error", f)
		}
	}
	if s := Format(2).String(); s != "Format(2)" {
		t.Errorf("String = %q, want Format(2)", s)
	}
	for _, text := range []string{"", " ", "yaml", "KEY-made-up"} {
		kept := Text
		if err := kept.UnmarshalText([]byte(text)); err == nil || kept != Text || strings.Contains(err.Error(), "KEY") {
			t.Errorf("UnmarshalText(%q) = %v (%v), want an error without the text, and the value kept", text, kept, err)
		}
	}
}
