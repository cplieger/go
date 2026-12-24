package envx

import (
	"strconv"
	"testing"
	"testing/fstest"
)

// blankValues are blank values from each class the refusal covers:
// White_Space, and each source of Default_Ignorable_Code_Point
// (Other_Default_Ignorable_Code_Point, the format characters and the variation
// selectors), alone and mixed.
var blankValues = map[string]string{
	"a space":                       " ",
	"a tab and a newline":           "\t\n",
	"a no-break space":              "\u00a0",
	"an ideographic space":          "\u3000",
	"a byte-order mark":             "\ufeff",
	"a zero-width space":            "\u200b",
	"a zero-width joiner":           "\u200d",
	"a soft hyphen":                 "\u00ad",
	"a variation selector":          "\ufe0f",
	"a supplementary variation sel": "\U000E0100",
	"a BOM, a selector and a space": "\ufeff\ufe0e ",
	"a Hangul filler":               "\u3164",
	"a Hangul choseong filler":      "\u115f",
	"a halfwidth Hangul filler":     "\uffa0",
	"a combining grapheme joiner":   "\u034f",
	"a Khmer inherent vowel":        "\u17b4",
	"a reserved ignorable":          "\u2065",
	"a language tag":                "\U000E0001",
	"an unassigned tag":             "\U000E0000",
	"a Mongolian vowel separator":   "\u180e",
	"a filler between spaces":       " \u3164\u00a0",
}

// TestSecret_blank_value_is_refused_on_both_channels pins that a blank secret
// is ErrBlankSecret whether it arrives in KEY or in the file KEY_FILE names,
// through Secret and OptionalSecret alike.
func TestSecret_blank_value_is_refused_on_both_channels(t *testing.T) {
	key := K("ENVX_BLANK")
	for name, value := range blankValues {
		channels := map[string]Source{
			"KEY": {Lookup: mapLookup(map[string]string{"ENVX_BLANK": value})},
			"KEY_FILE": {
				Lookup: mapLookup(map[string]string{"ENVX_BLANK_FILE": "token"}),
				Open:   (&fakeOpener{files: fstest.MapFS{"token": {Data: []byte(value)}}}).Open,
			},
		}
		for channel, src := range channels {
			t.Run(channel+": "+name, func(t *testing.T) {
				v, err := src.Secret(key)
				assertSecretErr(t, err, ErrBlankSecret)
				if !v.IsZero() {
					t.Errorf("Secret = %q, want the zero Secret", v.Reveal())
				}
				ov, ok, oerr := src.OptionalSecret(key)
				assertSecretErr(t, oerr, ErrBlankSecret)
				if ok || !ov.IsZero() {
					t.Errorf("OptionalSecret = (%q, %v), want (zero, false)", ov.Reveal(), ok)
				}
			})
		}
	}
}

// TestSecret_nonblank_value_keeps_its_bytes pins that a value with one
// non-blank character keeps every byte on KEY, blank characters included, and
// that the file channel drops the one line ending each file here ends with.
// Characters outside both properties are non-blank: a control character, and
// the format characters Unicode leaves out of Default_Ignorable_Code_Point,
// which are an Arabic number sign, the first and last interlinear annotation
// characters, a Kaithi number sign and the first and last Egyptian hieroglyph
// format characters.
func TestSecret_nonblank_value_keeps_its_bytes(t *testing.T) {
	key := K("ENVX_PAD")
	values := []string{
		" tok ", "\ttok\t", "\ufefftok", "tok\u200b", "\u00a0x\u00a0", "x\ufe0f", "  .  ", "\u3164x", "\u0001",
		"\u0600", "\ufff9", "\ufffb", "\U000110BD", "\U00013430", "\U0001343F",
	}
	for _, value := range values {
		t.Run("KEY: "+strconv.Quote(value), func(t *testing.T) {
			v, err := Source{Lookup: mapLookup(map[string]string{"ENVX_PAD": value})}.Secret(key)
			if err != nil || v.Reveal() != value {
				t.Errorf("Secret = (%q, %v), want (%q, nil)", v.Reveal(), err, value)
			}
		})
		t.Run("KEY_FILE: "+strconv.Quote(value), func(t *testing.T) {
			o := &fakeOpener{files: fstest.MapFS{"token": {Data: []byte(value + "\n")}}}
			v, err := Source{Lookup: mapLookup(map[string]string{"ENVX_PAD_FILE": "token"}), Open: o.Open}.Secret(key)
			if err != nil || v.Reveal() != value {
				t.Errorf("Secret = (%q, %v), want (%q, nil)", v.Reveal(), err, value)
			}
		})
	}
}

// TestSecret_blank_KEY_error_names_its_fix pins the refusal's text: it names
// KEY and the fix by variable, never the value.
func TestSecret_blank_KEY_error_names_its_fix(t *testing.T) {
	_, err := Source{Lookup: mapLookup(map[string]string{"ENVX_BLANK": "\ufeff"})}.Secret(K("ENVX_BLANK"))
	want := "secret ENVX_BLANK: secret is blank (empty or only white space and default-ignorable characters); set ENVX_BLANK to the secret, or ENVX_BLANK_FILE to its file's path"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}
