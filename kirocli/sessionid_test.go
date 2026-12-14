package kirocli_test

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func TestParseSessionID(t *testing.T) {
	admit := map[string]string{
		"short":              "sess_abc",
		"not hex":            "sess_step",
		"underscore":         "sess_a_b",
		"digit":              "sess_1",
		"dash only":          "sess_-",
		"underscore only":    "sess__",
		"upper-case uuid":    "sess_0F8FAD5B-D9CB-469F-A165-70867728950E",
		"lower-case uuid":    "sess_b59b9882-2f77-43ce-b0bd-593fd6e50309",
		"over 128 bytes":     "sess_" + strings.Repeat("a", 200),
		"exactly 255 bytes":  "sess_" + strings.Repeat("Z", 250),
		"every allowed byte": "sess_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_",
	}
	for name, s := range admit {
		t.Run("admits "+name, func(t *testing.T) {
			id, err := kirocli.ParseSessionID(s)
			if err != nil {
				t.Fatalf("ParseSessionID(%q) = %v, want nil", s, err)
			}
			if id.String() != s {
				t.Errorf("String() = %q, want %q", id.String(), s)
			}
		})
	}
	refuse := map[string]string{
		"empty":             "",
		"prefix only":       "sess_",
		"no underscore":     "sess",
		"upper-case prefix": "Sess_abc",
		"bare uuid":         "b59b9882-2f77-43ce-b0bd-593fd6e50309",
		"leading byte":      "xsess_abc",
		"leading space":     " sess_abc",
		"separator":         "sess_abc/def",
		"backslash":         `sess_abc\def`,
		"traversal":         "sess_../..",
		"dot":               "sess_a.b",
		"space":             "sess_a b",
		"newline":           "sess_abc\n",
		"nul":               "sess_abc\x00",
		"glob":              "sess_*",
		"colon":             "sess_a:b",
		"non-ascii":         "sess_é",
		"invalid utf-8":     "sess_\xff",
		"256 bytes":         "sess_" + strings.Repeat("Z", 251),
	}
	for name, s := range refuse {
		t.Run("refuses "+name, func(t *testing.T) {
			id, err := kirocli.ParseSessionID(s)
			if err == nil {
				t.Fatalf("ParseSessionID(%q) = %q, want an error", s, id)
			}
			if id != (kirocli.SessionID{}) {
				t.Errorf("ParseSessionID(%q) returned %q with its error, want the zero id", s, id)
			}
			if _, fixed := kirocli.ParseSessionID(""); err.Error() != fixed.Error() {
				t.Errorf("error %q differs from the fixed reason %q", err, fixed)
			}
		})
	}
}

// TestParseSessionID_realIDs runs the gate over every id in testdata/session-ids.txt: ids taken from the test data of
// two applications that read kiro-cli's store, recorded at the kiro-cli versions they pin, and one a live kiro-cli
// wrote.
func TestParseSessionID_realIDs(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "session-ids.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		s := sc.Text()
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		n++
		id, err := kirocli.ParseSessionID(s)
		if err != nil || id.String() != s {
			t.Errorf("ParseSessionID(%q) = %q, %v; want it admitted unchanged", s, id, err)
		}
	}
	if n < 120 {
		t.Errorf("read %d ids, want the whole corpus of at least 120", n)
	}
}
