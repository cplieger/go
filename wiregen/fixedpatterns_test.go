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
	"github.com/cplieger/go/wiregen/v3/testdata/openapi"
	"github.com/cplieger/go/wiregen/v3/testdata/patterns"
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
// integer-keyed map and a declared header.
func patternsReg() *testRegistry {
	r := newTestRegistry(wiregen.WithTransportImport("./api-client.js"))
	r.Types = []wiregen.Type{wiregen.TypeRef[patterns.Quoted](), wiregen.TypeRef[patterns.Keyed]()}
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[patterns.Shade]()}
	r.Endpoints = []wiregen.Endpoint{{
		Name: "save", Method: "POST", Path: "/api/save", Kind: wiregen.KindJSON,
		Request: wiregen.TypeRef[patterns.Quoted](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[patterns.Keyed]()}},
		Headers: []wiregen.Header{{Name: "Idempotency-Key", Arg: "idempotencyKey", MinBytes: 1, MaxBytes: 255}},
	}}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "1"}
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
	doc := mustGen(t, patternsReg().openapiFile)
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
		"/paths/~1api~1save/post/parameters/0/schema/pattern":                 httpwire.PatternHeader,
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
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.openapi.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden document: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		docs[filepath.Base(f)] = b
	}
	for name, r := range map[string]*testRegistry{"bounds": boundsReg(), "full": fullReg(), "patterns": patternsReg()} {
		docs[name] = []byte(mustGen(t, r.openapiFile))
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			if _, err := httpwire.ParseSchema(doc); err != nil {
				t.Errorf("ParseSchema: %v", err)
			}
			for at, p := range docPatterns(t, doc) {
				if !httpwire.IsWirePattern(p) {
					t.Errorf("%s = %q, which httpwire.IsWirePattern refuses", at, p)
				}
			}
		})
	}
}

// stampedReg registers Stamped, whose field's schema is the Mapping schema.
func stampedReg(schema map[string]any) *testRegistry {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[openapi.Stamped]()}
	r.Mappings = map[string]wiregen.Mapping{openapiPkg + ".Stamp": {TS: "number", Decoder: "reqNum", Schema: schema}}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "1"}
	return r
}

// A Mapping's schema reaches the document as written, so Generate holds it to
// what httpwire's ParseSchema reads: a pattern of its own or a keyword
// outside the closed set is refused, naming the place.
func TestMappingSchemaHeldToParseSchema(t *testing.T) {
	for _, tc := range []struct {
		name   string
		schema map[string]any
		want   string
	}{
		{"an app pattern", map[string]any{"type": "string", "pattern": "^[a-z]+$"}, `/components/schemas/Stamped/properties/at: pattern "^[a-z]+$" is not one of the fixed wire patterns`},
		{"a keyword outside the set", map[string]any{"type": "integer", "multipleOf": 5}, `/components/schemas/Stamped/properties/at`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := stampedReg(tc.schema)
			_, err := r.openapiFile(t.Context())
			if err == nil {
				t.Fatal("Generate accepted a document httpwire cannot read")
			}
			for _, want := range []string{"wiregen: the OpenAPI document is not one httpwire reads", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to name %q", err, want)
				}
			}
		})
	}
	t.Run("a schema inside the set", func(t *testing.T) {
		r := stampedReg(map[string]any{"type": "string", "maxLength": 20, "pattern": httpwire.PatternJSONInt})
		mustGen(t, r.openapiFile)
	})
}
