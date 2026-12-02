package sealed

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// writeRecordText is a write record docs/format.md's grammar accepts or
// refuses: the line its refusal names and a phrase of the reason, or line
// 0 for a record it accepts.
type writeRecordText struct {
	name string
	text string
	says string
	line int
}

// writeRecordTexts returns records of docs/format.md's write record grammar
// (ABNF, RFC 5234, with RFC 7405's case-sensitive strings) and rules, built
// from the vectors' key ids.
func writeRecordTexts(tb testing.TB) []writeRecordText {
	tb.Helper()
	ids := map[string]string{}
	for _, k := range loadVectors(tb).Keys {
		ids[k.Name] = k.ID
	}
	a, b := ids["K1"], ids["K2"]
	c := strings.Repeat("0", 32)
	ver := "sealed-key-write/v1\n"
	return []writeRecordText{
		{"a first Create", ver + "prior\nattempted " + a + "\n", "", 0},
		{"a Create retried", ver + "prior\nattempted " + a + "\nattempted " + b + "\n", "", 0},
		{"a Rotate", ver + "prior " + a + "\nattempted " + b + " " + a + "\n", "", 0},
		{"a Rotate retried", ver + "prior " + a + "\nattempted " + b + " " + a + "\nattempted " + c + " " + a + "\n", "", 0},
		{"a Retire", ver + "prior " + b + " " + a + "\nattempted " + b + "\n", "", 0},
		{"a Retire put back", ver + "prior " + b + " " + a + "\nattempted " + b + "\nattempted " + b + " " + a + "\n", "", 0},
		{"empty", "", "version line", 1},
		{"a key file", "sealed-key/v1\n", "version line", 1},
		{"newer version", "sealed-key-write/v2\nprior\nattempted " + a + "\n", "version line", 1},
		{"CRLF", strings.ReplaceAll(ver+"prior\nattempted "+a+"\n", "\n", "\r\n"), "version line", 1},
		{"no final line feed", ver + "prior\nattempted " + a, "line feed", 3},
		{"version line only", ver, "no attempted line", 2},
		{"no attempted line", ver + "prior " + a + "\n", "no attempted line", 3},
		{"no prior line", ver + "attempted " + a + "\n", "no attempted line", 3},
		{"attempted first", ver + "attempted " + a + "\nprior\n", "not a prior line", 2},
		{"three ids on the prior line", ver + "prior " + a + " " + b + " " + c + "\nattempted " + a + "\n", "not a prior line", 2},
		{"no ids on the attempted line", ver + "prior\nattempted\n", "not a attempted line", 3},
		{"three attempted lines", ver + "prior\nattempted " + a + "\nattempted " + b + "\nattempted " + c + "\n", "more than two", 5},
		{"two spaces", ver + "prior\nattempted  " + a + "\n", "not a attempted line", 3},
		{"trailing space", ver + "prior \nattempted " + a + "\n", "not a prior line", 2},
		{"uppercase id", ver + "prior\nattempted " + strings.ToUpper(a) + "\n", "not a attempted line", 3},
		{"31-character id", ver + "prior\nattempted " + a[1:] + "\n", "not a attempted line", 3},
		{"a key-length run", ver + "prior\nattempted " + a + b + "\n", "not a attempted line", 3},
		{"equal ids on a line", ver + "prior " + a + " " + a + "\nattempted " + b + "\n", "not a prior line", 2},
		{"equal attempted lines", ver + "prior\nattempted " + a + "\nattempted " + a + "\n", "same ids as line 3", 4},
	}
}

// TestWriteRecordGrammar checks the write record parser and encoder against
// docs/format.md: each record the grammar accepts parses to its ids and
// encodes back to its bytes, one spelling per state; every other is
// ErrKeyFileFormat naming the record's path and the line, and holding no
// hex run an id would leave.
func TestWriteRecordGrammar(t *testing.T) {
	const name = testKeyPath + recordSuffix
	for _, c := range writeRecordTexts(t) {
		t.Run(c.name, func(t *testing.T) {
			rec, err := parseWriteRecord(name, []byte(c.text))
			if c.line == 0 {
				if err != nil {
					t.Fatalf("parseWriteRecord: %v", err)
				}
				if got := string(encodeWriteRecord(&rec)); got != c.text {
					t.Errorf("encodeWriteRecord = %q, want %q", got, c.text)
				}
				return
			}
			if !errors.Is(err, ErrKeyFileFormat) {
				t.Fatalf("parseWriteRecord = %+v, %v; want ErrKeyFileFormat", rec, err)
			}
			msg := err.Error()
			if want := fmt.Sprintf("%s: line %d: ", name, c.line); !strings.Contains(msg, want) {
				t.Errorf("%q does not name %q", msg, want)
			}
			if !strings.Contains(msg, c.says) {
				t.Errorf("%q does not say %q", msg, c.says)
			}
			if hexRun.MatchString(msg) {
				t.Errorf("%q holds a hex run of 32 or more", msg)
			}
		})
	}
}

// TestWriteRecordNext checks which rings a write's record names beside its
// own (docs/durability.md "Writes that survive a power loss"): none before
// the KeyFile's first unproven write; then the one ring a power loss can
// still leave at the path, the ring found there when the record names it,
// else the record's latest; never the new ring twice.
func TestWriteRecordNext(t *testing.T) {
	ids := func(c, p string) KeyIDs {
		return KeyIDs{Current: strings.Repeat(c, 32), Previous: strings.Repeat(p, 32)}
	}
	a, b, c, d := ids("a", ""), ids("b", "a"), ids("c", "a"), ids("d", "a")
	for _, tc := range []struct {
		name string
		got  pendingWrite
		want [2]KeyIDs
	}{
		{"no record", (&pendingWrite{}).next(a, a, b), [2]KeyIDs{b}},
		{"the path holds the record's ring", (&pendingWrite{prior: a, attempted: [2]KeyIDs{b}}).next(a, b, c), [2]KeyIDs{b, c}},
		{"the path holds the installed ring", (&pendingWrite{prior: a, attempted: [2]KeyIDs{b}}).next(a, a, c), [2]KeyIDs{b, c}},
		{"the path holds the earlier of two", (&pendingWrite{prior: a, attempted: [2]KeyIDs{b, c}}).next(a, b, d), [2]KeyIDs{b, d}},
		{"the path holds the later of two", (&pendingWrite{prior: a, attempted: [2]KeyIDs{b, c}}).next(a, c, d), [2]KeyIDs{c, d}},
		{"the new ring is the record's", (&pendingWrite{prior: a, attempted: [2]KeyIDs{b}}).next(a, a, b), [2]KeyIDs{b}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got.prior != a || tc.got.attempted != tc.want {
				t.Errorf("next = prior %+v, attempted %+v; want prior %+v, attempted %+v", tc.got.prior, tc.got.attempted, a, tc.want)
			}
		})
	}
}
