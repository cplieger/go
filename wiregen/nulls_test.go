package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/nulls"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

func nullsReg(t testing.TB) *testRegistry {
	r := newEndpointRegistry(t, httpwire.Endpoint{
		Name: "push.subscribe", Method: "POST", Path: "/api/subscribe",
		Request: typ[nulls.Subscribe](), Response: typ[nulls.Subscribe](),
	})
	r.Types = []wiregen.Type{wiregen.TypeRef[nulls.Subscribe]()}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "nulls", Version: "0"}
	return r
}

// httpwire.Null[T] is published as T's schema plus null,
// with T's bounds, in both directions; as a member it is required, and
// through a pointer a request may also leave it out. TS reads it as
// `T | null`.
func TestNullMember(t *testing.T) {
	r := nullsReg(t)
	doc := mustGen(t, r.openapiFile)
	request := compiled(t, doc, "#/paths/~1api~1subscribe/post/requestBody/content/application~1json/schema")
	response := compiled(t, doc, "#/paths/~1api~1subscribe/post/responses/200/content/application~1json/schema")
	for name, tc := range map[string]struct {
		request, response bool // whether each side's schema admits body
		body              string
	}{
		"both null":               {true, true, `{"expirationTime":null,"maybe":null}`},
		"both values":             {true, true, `{"expirationTime":5,"maybe":9007199254740991}`},
		"a pointer left out":      {true, false, `{"expirationTime":null}`},
		"a required left out":     {false, false, `{"maybe":null}`},
		"a value past its Range":  {false, false, `{"expirationTime":9007199254740992,"maybe":null}`},
		"a value below its Range": {false, false, `{"expirationTime":-1,"maybe":null}`},
		"a value of another kind": {false, false, `{"expirationTime":"5","maybe":null}`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := validates(t, request, tc.body) == nil; got != tc.request {
				t.Errorf("request schema admits %s: %v, want %v", tc.body, got, tc.request)
			}
			if got := validates(t, response, tc.body) == nil; got != tc.response {
				t.Errorf("response schema admits %s: %v, want %v", tc.body, got, tc.response)
			}
		})
	}
	t.Run("TS", func(t *testing.T) {
		types := mustGen(t, r.typesFile)
		for _, want := range []string{"expirationTime: number | null;", "maybe: number | null;", "maybe?: number | null;"} {
			if !strings.Contains(types, want) {
				t.Errorf("types do not declare %q:\n%s", want, types)
			}
		}
	})
	t.Run("the decoder", func(t *testing.T) {
		got := decodeVerdicts(t, r, "decodeSubscribe", []string{
			`{"expirationTime":null,"maybe":null}`, `{"expirationTime":5,"maybe":6}`,
			`{"expirationTime":9007199254740992,"maybe":null}`, `{"maybe":null}`,
		})
		ok := []bool{true, true, false, false}
		for i, v := range got {
			if (v == "ok") != ok[i] {
				t.Errorf("body %d: %s, want ok %v", i, v, ok[i])
			}
		}
	})
}

// A Null whose V can encode as null would read back as Valid false, a
// const tag pins a value a Null can leave null, and a URL argument has no
// null, so wiregen refuses each.
func TestNullRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		r    func(t testing.TB) *testRegistry
		want string
	}{
		"a Null of a slice": {func(t testing.TB) *testRegistry {
			r := newTestRegistry()
			r.Types = []wiregen.Type{wiregen.TypeRef[nulls.NullList]()}
			return r
		}, "would read back as Valid false"},
		"a Null pinned by a const tag": {func(t testing.TB) *testRegistry {
			r := newTestRegistry()
			r.Types = []wiregen.Type{wiregen.TypeRef[nulls.NullConst]()}
			return r
		}, "an httpwire.Null can be null"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := tc.r(t).typesFile(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("generate: %v, want an error saying %q", err, tc.want)
			}
		})
	}
	// A URL argument is never null: httpwire's Derive refuses a Null query
	// field, so none reaches Generate.
	t.Run("a Null query field", func(t *testing.T) {
		_, err := httpwire.Derive(rowsTable(t, httpwire.Endpoint{Name: "items.since", Method: "GET", Path: "/api/since", Query: typ[nulls.NullQuery]()}), table.GuardCodes)
		if want := `Query field "since" is httpwire.Null`; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Derive = %v, want a refusal %q", err, want)
		}
	})
}
