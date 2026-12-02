package httpwire

import (
	"strings"
	"testing"
	"time"
)

// The pinned forms follow RFC 8785 for objects, strings and whitespace, and
// write each number as its significant digits and the decimal exponent of
// the last digit, so two values a double would merge stay apart.
func TestCanonicalJSON(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"1E+00":                         {`1E+00`, `1e0`},
		"120":                           {`120`, `12e1`},
		"0.00120":                       {`0.00120`, `12e-4`},
		"-0.0e7":                        {`-0.0e7`, `0`},
		"-0":                            {`-0`, `0`},
		"one spelled four ways":         {`[1,1.0,10e-1,1e0]`, `[1e0,1e0,1e0,1e0]`},
		"a negative decimal":            {`-12.50`, `-125e-1`},
		"an exponent with zeros":        {`5e007`, `5e7`},
		"a negative zero exponent":      {`5e-0`, `5e0`},
		"2^53":                          {`9007199254740992`, `9007199254740992e0`},
		"2^53 + 1":                      {`9007199254740993`, `9007199254740993e0`},
		"a decimal past a double":       {`0.12345678901234567890123`, `12345678901234567890123e-23`},
		"members sorted, no whitespace": {"{ \"b\" : 1,\n\t\"a\" : [ true , false , null ] }", `{"a":[true,false,null],"b":1e0}`},
		"U+10000 sorts before U+E000":   {`{"\uE000":1,"\ud800\udc00":2}`, "{\"\U00010000\":2e0,\"\uE000\":1e0}"},
		"nested objects in arrays":      {`[{"z":1,"y":2},{"b":[{"d":1,"c":2}]}]`, `[{"y":2e0,"z":1e0},{"b":[{"c":2e0,"d":1e0}]}]`},
		"array order is kept":           {`[2,1]`, `[2e0,1e0]`},
		"escapes undone":                {`"\u0061\/\u00e9\u2028"`, "\"a/\u00e9\u2028\""},
		"the short escapes":             {`"\"\\\b\f\n\r\t"`, `"\"\\\b\f\n\r\t"`},
		"other controls in lower hex":   {`"\u0001\u001F\u007f"`, "\"\\u0001\\u001f\u007f\""},
		"composed":                      {`"\u00e9"`, "\"\u00e9\""},
		"decomposed":                    {`"e\u0301"`, "\"e\u0301\""},
		"a valid surrogate pair":        {`"\ud83d\ude00"`, "\"\U0001F600\""},
		"empty containers":              {`{"a":{},"b":[]}`, `{"a":{},"b":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := canonicalJSON([]byte(tc.in))
			if err != nil || string(got) != tc.want {
				t.Errorf("canonicalJSON(%s) = %s, %v, want %s", tc.in, got, err, tc.want)
			}
		})
	}
}

// Past 18 digits the exponent is adjusted as a digit string, so a carry or
// a borrow across a power of ten moves its length.
func TestCanonicalJSONLongExponents(t *testing.T) {
	nines18, nines19 := strings.Repeat("9", 18), strings.Repeat("9", 19)
	for name, tc := range map[string]struct{ in, want string }{
		"18 digits, adjusted down":       {"1.5e" + nines18, "15e" + strings.Repeat("9", 17) + "8"},
		"18 digits, carried to 19":       {"10e" + nines18, "1e1" + strings.Repeat("0", 18)},
		"19 digits, carried to 20":       {"10e" + nines19, "1e1" + strings.Repeat("0", 19)},
		"20 digits, borrowed to 19":      {"1.5e1" + strings.Repeat("0", 19), "15e" + nines19},
		"a negative one, borrowed":       {"0.1e-" + nines19, "1e-1" + strings.Repeat("0", 19)},
		"a negative one, carried toward": {"100e-1" + strings.Repeat("0", 19), "1e-" + nines18 + "8"},
		"crossing zero":                  {"1000e-0000000000000000000003", "1e0"},
		"leading zeros past 18":          {"1e" + strings.Repeat("0", 30) + "5", "1e5"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := canonicalJSON([]byte(tc.in))
			if err != nil || string(got) != tc.want {
				t.Errorf("canonicalJSON(%s) = %s, %v, want %s", tc.in, got, err, tc.want)
			}
		})
	}
}

// A number's cost is its text's length, never its magnitude: a body of tiny
// numbers and one exponent a mebibyte long are each read in linear time.
func TestCanonicalJSONCost(t *testing.T) {
	tiny := "[" + strings.Repeat("1e-999999,", 65536/10) + "1]"
	huge := "1e" + strings.Repeat("7", 1<<20)
	for name, tc := range map[string]struct{ in, want string }{
		"64 KiB of 1e-999999":   {tiny, "[" + strings.Repeat("1e-999999,", 65536/10) + "1e0]"},
		"a 1 MiB exponent":      {huge, huge},
		"a 1 MiB exponent less": {"1.5" + huge[1:], "15e" + strings.Repeat("7", 1<<20-1) + "6"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			got, err := canonicalJSON([]byte(tc.in))
			if err != nil || string(got) != tc.want {
				t.Errorf("canonicalJSON gave %d bytes, %v, want %d bytes", len(got), err, len(tc.want))
			}
			if d := time.Since(start); d > time.Second {
				t.Errorf("canonicalJSON took %v, want linear time", d)
			}
		})
	}
}
