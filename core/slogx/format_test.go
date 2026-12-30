package slogx

import (
	"strings"
	"testing"
)

func TestParseFormat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		raw        string
		def        Format
		wantFormat Format
		wantOK     bool
	}{
		{name: "empty uses default and is not an error", raw: "", def: Text, wantFormat: Text, wantOK: true},
		{name: "empty honors a json default", raw: "", def: JSON, wantFormat: JSON, wantOK: true},
		{name: "whitespace only is treated as empty", raw: "   ", def: JSON, wantFormat: JSON, wantOK: true},
		{name: "text", raw: "text", def: JSON, wantFormat: Text, wantOK: true},
		{name: "json", raw: "json", def: Text, wantFormat: JSON, wantOK: true},
		{name: "uppercase", raw: "JSON", def: Text, wantFormat: JSON, wantOK: true},
		{name: "mixed case", raw: "Text", def: JSON, wantFormat: Text, wantOK: true},
		{name: "surrounding space is trimmed", raw: "  json  ", def: Text, wantFormat: JSON, wantOK: true},
		{name: "unrecognized falls back and flags", raw: "logfmt", def: JSON, wantFormat: JSON, wantOK: false},
		{name: "unrecognized honors a text default", raw: "yaml", def: Text, wantFormat: Text, wantOK: false},
		{name: "partial match is not accepted", raw: "jso", def: Text, wantFormat: Text, wantOK: false},
		{name: "superstring is not accepted", raw: "jsonl", def: Text, wantFormat: Text, wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotFormat, gotOK := ParseFormat(tc.raw, tc.def)
			if gotFormat != tc.wantFormat {
				t.Errorf("ParseFormat(%q, %v) format = %v, want %v", tc.raw, tc.def, gotFormat, tc.wantFormat)
			}
			if gotOK != tc.wantOK {
				t.Errorf("ParseFormat(%q, %v) ok = %v, want %v", tc.raw, tc.def, gotOK, tc.wantOK)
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
	if err := loud.UnmarshalText([]byte(" JSON ")); err != nil || loud != JSON {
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
		kept := JSON
		if err := kept.UnmarshalText([]byte(text)); err == nil || kept != JSON || strings.Contains(err.Error(), "KEY") {
			t.Errorf("UnmarshalText(%q) = %v (%v), want an error without the text, and the value kept", text, kept, err)
		}
	}
}
