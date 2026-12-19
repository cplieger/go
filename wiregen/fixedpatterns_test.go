package wiregen_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/patterns"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

const patternsPkg = "github.com/cplieger/go/wiregen/v3/testdata/patterns"

// A Pattern method on a type a wire type holds is refused naming the field,
// whatever the type resolves to; one on a type nothing reaches is not read.
func TestPatternMethodRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		types []wiregen.Type
		enums []wiregen.EnumRef
		want  string
	}{
		{"a field", []wiregen.Type{wiregen.TypeRef[patterns.HasSlug]()}, nil, patternsPkg + ".HasSlug.Slug: " + patternsPkg + ".Slug declares Pattern"},
		{"a slice element", []wiregen.Type{wiregen.TypeRef[patterns.HasSlugs]()}, nil, patternsPkg + ".HasSlugs.Slugs: element: " + patternsPkg + ".Slug declares Pattern"},
		{"a map value", []wiregen.Type{wiregen.TypeRef[patterns.HasSlugMap]()}, nil, patternsPkg + ".HasSlugMap.BySlug: map value: " + patternsPkg + ".Slug declares Pattern"},
		{"a registered enum", []wiregen.Type{wiregen.TypeRef[patterns.HasTone]()}, []wiregen.EnumRef{wiregen.StringEnum[patterns.Tone]()}, patternsPkg + ".HasTone.Tone: " + patternsPkg + ".Tone declares Pattern"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRegistry()
			r.Types, r.Enums = tc.types, tc.enums
			requireGenerateError(t, r, tc.want)
		})
	}
	t.Run("a type nothing reaches", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[patterns.Plain]()}
		mustGen(t, r.typesFile)
	})
}

// patternsReg renders ,string fields of each kind, a signed and an unsigned
// integer-keyed map and a Keyed row's header parameters.
func patternsReg(t testing.TB) *testRegistry {
	r := newEndpointRegistry(t, httpwire.Endpoint{
		Name: "items.change", Method: "POST", Path: "/api/save/change", Keyed: true,
		Access:  httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
		Request: typ[patterns.Quoted](), Response: typ[patterns.Keyed](),
	})
	r.Types = []wiregen.Type{wiregen.TypeRef[patterns.Quoted](), wiregen.TypeRef[patterns.Keyed]()}
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[patterns.Shade]()}
	return r
}

// patternsIn returns every pattern member of a schema anywhere in v, by its
// JSON pointer. A property named "pattern" holds an object, so a string
// value is a pattern keyword.
func patternsIn(v any, at string, out map[string]string) {
	switch v := v.(type) {
	case map[string]any:
		for k, m := range v {
			if s, ok := m.(string); ok && k == "pattern" {
				out[at+"/pattern"] = s
				continue
			}
			patternsIn(m, at+"/"+strings.NewReplacer("~", "~0", "/", "~1").Replace(k), out)
		}
	case []any:
		for i, m := range v {
			patternsIn(m, at+"/"+strconv.Itoa(i), out)
		}
	}
}

func docPatterns(t *testing.T, doc []byte) map[string]string {
	t.Helper()
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	patternsIn(v, "", out)
	return out
}

// Every pattern the document carries is one of httpwire's six, the one its
// field's kind names.
func TestFixedPatternsAreHTTPWires(t *testing.T) {
	doc := mustGen(t, patternsReg(t).openapiFile)
	got := docPatterns(t, []byte(doc))
	if len(got) == 0 {
		t.Fatalf("no pattern in:\n%s", doc)
	}
	for at, p := range got {
		if !httpwire.IsWirePattern(p) {
			t.Errorf("%s = %q, which httpwire.IsWirePattern refuses", at, p)
		}
	}
	for at, want := range map[string]string{
		"/components/schemas/Quoted/properties/str/pattern":                   httpwire.PatternJSONString,
		"/components/schemas/Quoted/properties/shade/pattern":                 httpwire.PatternJSONString,
		"/components/schemas/Quoted/properties/num/pattern":                   httpwire.PatternJSONNumber,
		"/components/schemas/Quoted/properties/int/pattern":                   httpwire.PatternJSONInt,
		"/components/schemas/Quoted/properties/uint/pattern":                  httpwire.PatternJSONUint,
		"/components/schemas/Quoted/properties/bool/pattern":                  httpwire.PatternJSONBool,
		"/components/schemas/Keyed/properties/signed/propertyNames/pattern":   httpwire.PatternJSONInt,
		"/components/schemas/Keyed/properties/unsigned/propertyNames/pattern": httpwire.PatternJSONUint,
		"/paths/~1api~1save~1change/post/parameters/0/schema/pattern":         httpwire.PatternHeader,
	} {
		if got[at] != want {
			t.Errorf("%s = %q, want %q", at, got[at], want)
		}
	}
}

// Every document wiregen's goldens and fixtures hold is one httpwire's
// binder reads.
func TestGoldenDocumentsParse(t *testing.T) {
	docs := map[string][]byte{}
	golden := filepath.Join("testdata", "golden")
	files, err := filepath.Glob(filepath.Join(golden, "*.openapi.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden document: %v", err)
	}
	for _, f := range append(files, filepath.Join(golden, "table", "openapi.json")) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(golden, f)
		if err != nil {
			t.Fatal(err)
		}
		docs[filepath.ToSlash(rel)] = b
	}
	for name, r := range map[string]*testRegistry{"bounds": boundsReg(), "full": fullReg(t), "patterns": patternsReg(t)} {
		docs[name] = []byte(mustGen(t, r.openapiFile))
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			for at, p := range docPatterns(t, doc) {
				if !httpwire.IsWirePattern(p) {
					t.Errorf("%s = %q, which httpwire.IsWirePattern refuses", at, p)
				}
			}
		})
	}
}
