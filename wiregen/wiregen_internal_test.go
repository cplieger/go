package wiregen

import (
	"strings"
	"testing"
)

// White-box (package wiregen) unit tests for the unexported name/identifier
// helpers in wiregen.go. Shared helpers and fixtures for the internal test
// files (ast_engine_test.go, emitters_test.go) also live here.

// --- shared internal test helpers ---

const (
	basicPkg    = "github.com/cplieger/go/wiregen/v3/testdata/basic"
	edgesPkg    = "github.com/cplieger/go/wiregen/v3/testdata/edges"
	crossrefPkg = "github.com/cplieger/go/wiregen/v3/testdata/crossref"
)

// checkContains and checkNotContains are the generated-output checks in
// report-a-verdict form. The former helpers were named mustContain and
// mustNotContain, which read as aborting (the must* convention) while they only
// ever reported. These keep the shared message but say plainly that they
// report, and each still marks itself a helper so the failure points at the
// assertion's line.
func checkContains(t *testing.T, label, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Errorf("%s: output is missing %q\n--- output ---\n%s", label, want, out)
	}
}

func checkNotContains(t *testing.T, label, out, bad string) {
	t.Helper()
	if strings.Contains(out, bad) {
		t.Errorf("%s: output unexpectedly contains %q\n--- output ---\n%s", label, bad, out)
	}
}

// markerIface is a named interface used to exercise TypeRef's
// nil-reflect.TypeOf fallback path.
type markerIface interface{ marker() }

// TestPathName_snakeCase pins (*generator).pathName's CamelCase/acronym →
// snake_case conversion used for decoder path segments. Each row isolates one
// case-boundary or acronym-boundary decision so the exact snake-casing is
// observable.
func TestPathName_snakeCase(t *testing.T) {
	r := mustGenerator(t, &Registry{})
	cases := []struct{ in, want string }{
		{"Z", "z"},                    // lone uppercase is lowercased
		{"aB", "a_b"},                 // lower→upper inserts underscore
		{"zB", "z_b"},                 // lower(z)→upper inserts underscore
		{"ABc", "a_bc"},               // acronym then word: A | Bc
		{"ZBc", "z_bc"},               // acronym (Z upper bound) then word
		{"0Bc", "0bc"},                // non-letter before upper: no underscore
		{"[Bc", "[bc"},                // char above 'Z' before upper: no underscore
		{"HTTPServer", "http_server"}, // acronym run then word
		{"AB", "ab"},                  // trailing acronym, no following lower
		{"ABac", "a_bac"},             // acronym then lower starting at 'a'
		{"AB{", "ab{"},                // following char above 'z': no underscore
		{"ABz", "a_bz"},               // following char at 'z' upper bound
		{"fooBar", "foo_bar"},         // plain camelCase boundary
	}
	for _, c := range cases {
		if got := r.pathName(c.in); got != c.want {
			t.Errorf("pathName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestEnumConstName_screamingSnake pins (*generator).enumConstName, which
// converts a Go enum type name into the SCREAMING_SNAKE const identifier (with
// a trailing "S") used for the runtime values array.
func TestEnumConstName_screamingSnake(t *testing.T) {
	r := mustGenerator(t, &Registry{})
	cases := []struct{ in, want string }{
		{"Ab", "ABS"},
		{"Zb", "ZBS"},
		{"aB", "A_BS"},
		{"zB", "Z_BS"},
		{"aBCd", "A_B_CDS"},
		{"aAb", "A_ABS"}, // word break before 'A', the lower bound of the range
		{"aZb", "A_ZBS"}, // word break before 'Z', the upper bound
	}
	for _, c := range cases {
		if got := r.enumConstName(c.in); got != c.want {
			t.Errorf("enumConstName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestSanitizeTSIdent_charClass pins sanitizeTSIdent's identifier char-class
// filter: letters / '_' / '$' are always kept; digits are kept only when
// something is already buffered (a leading digit is dropped).
func TestSanitizeTSIdent_charClass(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a", "a"},
		{"z", "z"},
		{"Z", "Z"},
		{"a0", "a0"},
		{"a9", "a9"},
		{"0a", "a"}, // leading digit dropped
	}
	for _, c := range cases {
		if got := sanitizeTSIdent(c.in); got != c.want {
			t.Errorf("sanitizeTSIdent(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestTypeOf_nil pins that TypeOf answers a nil type with the zero Type,
// which Generate refuses as an error, rather than panicking.
func TestTypeOf_nil(t *testing.T) {
	if got := TypeOf(nil); got != (Type{}) {
		t.Errorf("TypeOf(nil) = %+v, want the zero Type", got)
	}
}

// TestTypeRef_interfaceFallback pins TypeRef's nil-reflect.TypeOf guard: an
// interface type parameter has a nil zero value, so reflect.TypeOf returns nil
// and the code must fall back to reflect.TypeFor[T]() to resolve the name.
func TestTypeRef_interfaceFallback(t *testing.T) {
	// error is a builtin interface: PkgPath "" and Name "error".
	if got := TypeRef[error](); got != (Type{PkgPath: "", Name: "error"}) {
		t.Errorf("TypeRef[error]() = %+v, want {PkgPath:\"\" Name:\"error\"}", got)
	}
	// A named interface in this package resolves its name via the fallback.
	if got := TypeRef[markerIface](); got.Name != "markerIface" {
		t.Errorf("TypeRef[markerIface]().Name = %q, want %q", got.Name, "markerIface")
	}
}

// TestIsValidTSIdent pins isValidTSIdent's predicate: the empty string and a
// leading digit are rejected via the early return, and the char-class accepts
// letters, '_', '$', and a non-leading digit. The empty / leading-digit
// rejections are unreachable through tsPropName / tsMemberRef (wire names
// never start that way), so they need a direct test.
func TestIsValidTSIdent(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"0abc", false},
		{"9", false},
		{"content-type", false},
		{"a b", false},
		{"abc", true},
		{"_x", true},
		{"$x", true},
		{"a1", true},
		{"A", true},
		{"_", true},
		{"$", true},
	}
	for _, c := range cases {
		if got := isValidTSIdent(c.in); got != c.want {
			t.Errorf("isValidTSIdent(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
