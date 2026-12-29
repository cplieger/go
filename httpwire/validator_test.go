package httpwire_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// opaqueDoc is a document New only serves and hashes, so no refusal below
// can come from it.
var opaqueDoc = []byte(`{"openapi":"3.1.0"}`)

// A pointer request member is omit-only: the binder
// refuses null on one with invalid_body and malformed on the member, while
// a member whose type decodes itself is handed its null.
func TestNullOnARequestMember(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		code errcode.Code // "" for an answer the handler gives
		want []string
	}{
		"a pointer member left out":     {withItem(t, "alias", ""), "", nil},
		"a pointer member with a value": {withItem(t, "alias", `"b"`), "", nil},
		"a pointer member null":         {withItem(t, "alias", "null"), "invalid_body", []string{"alias=malformed"}},
		"a self-decoding member null":   {withItem(t, "even", "null"), "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, opaqueDoc)
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
			if tc.code == "" {
				if rec.Code != http.StatusNoContent || !d.ran() {
					t.Errorf("answer %d %s, ran %v; want 204 from the handler", rec.Code, rec.Body, d.ran())
				}
				return
			}
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != tc.code || !slices.Equal(fieldCodes(env), tc.want) || d.ran() {
				t.Errorf("answer %d %s %v, ran %v; want 400 %s %v", rec.Code, env.Code, fieldCodes(env), d.ran(), tc.code, tc.want)
			}
		})
	}
}

// The Go type and its methods are the only request check: every rule the
// document states is refused from the type, with the code the schema check
// gave, except a ,string integer's or an integer map key's spelling, which
// is malformed (encoding/json's verdict) where it was pattern.
func TestTheGoTypeIsTheOnlyRequestCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		method, target, body string
		status               int
		code                 errcode.Code
		want                 []string
	}{
		"a body value outside Values":        {http.MethodPost, "/api/items/put", withItem(t, "kind", `"tape"`), 400, "invalid_body", []string{"kind=enum"}},
		"a query value outside Values":       {http.MethodGet, "/api/items/all?limit=5&kind=tape", "", 400, "bad_query", []string{"kind=enum"}},
		"a path value outside Values":        {http.MethodGet, "/api/items/tape/7", "", 404, "invalid_path", nil},
		"a member of another case":           {http.MethodPost, "/api/items/put", withItem(t, "shape", `{"type":"circle","radius":1,"side":2}`), 400, "invalid_body", []string{"shape.side=union"}},
		"a tag naming no case":               {http.MethodPost, "/api/items/put", withItem(t, "shape", `{"type":"oval","radius":1}`), 400, "invalid_body", []string{"shape.type=union"}},
		"no tag":                             {http.MethodPost, "/api/items/put", withItem(t, "shape", `{"radius":1}`), 400, "invalid_body", []string{"shape.type=required"}},
		"a case's own member missing":        {http.MethodPost, "/api/items/put", withItem(t, "shape", `{"type":"circle"}`), 400, "invalid_body", []string{"shape.radius=required"}},
		"a required member missing":          {http.MethodPost, "/api/items/put", withItem(t, "name", ""), 400, "invalid_body", []string{"name=required"}},
		"a required member null":             {http.MethodPost, "/api/items/put", withItem(t, "name", "null"), 400, "invalid_body", []string{"name=required"}},
		"a ,string integer off its grammar":  {http.MethodPost, "/api/items/put", withItem(t, "copies", `"5x"`), 400, "invalid_body", []string{"copies=malformed"}},
		"an integer map key that is not one": {http.MethodPost, "/api/items/put", withItem(t, "slots", `{"x":"s"}`), 400, "invalid_body", []string{"slots[#1]=malformed"}},
		"an integer past its kind":           {http.MethodPost, "/api/items/put", withItem(t, "small", "128"), 400, "invalid_body", []string{"small=range"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, opaqueDoc)
			rec := serve(d.api, tc.method, tc.target, tc.body)
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || !slices.Equal(fieldCodes(env), tc.want) {
				t.Errorf("answer %d %s %v, want %d %s %v", rec.Code, env.Code, fieldCodes(env), tc.status, tc.code, tc.want)
			}
			if d.ran() {
				t.Error("the handler ran")
			}
		})
	}
	t.Run("a valid body of each case decodes", func(t *testing.T) {
		for _, s := range []string{`{"type":"circle","radius":2}`, `{"type":"square","side":3}`} {
			d := newDecodeAPI(t, opaqueDoc)
			if rec := serve(d.api, http.MethodPost, "/api/items/put", withItem(t, "shape", s)); rec.Code != http.StatusNoContent {
				t.Errorf("%s: answer %d %s", s, rec.Code, rec.Body)
			}
		}
	})
}

type (
	noValues   string
	dupValues  string
	longValues string
	intValues  int64
	plainUnion struct {
		Kind string `json:"kind"`
	}
	noTagUnion struct {
		Kind string `json:"kind"`
	}
	intTag struct {
		Kind int64 `json:"kind"`
	}
	mapCase struct {
		Kind string `json:"kind"`
	}
	strayCase struct {
		Kind string `json:"kind"`
	}
	retypedCase struct {
		Kind string `json:"kind"`
		N    int64  `json:"n,omitempty"`
	}
	tagInCase struct {
		Kind string `json:"kind"`
	}
	emptyCases struct {
		Kind string `json:"kind"`
	}
)

func (noValues) Bytes() (lo, hi int)    { return 0, 8 }
func (noValues) Values() []string       { return nil }
func (dupValues) Bytes() (lo, hi int)   { return 0, 8 }
func (dupValues) Values() []string      { return []string{"a", "b", "a"} }
func (longValues) Bytes() (lo, hi int)  { return 0, 2 }
func (longValues) Values() []string     { return []string{"ok", "too long"} }
func (intValues) Range() (lo, hi int64) { return 0, 9 }
func (intValues) Values() []string      { return []string{"1"} }

func (plainUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

func (noTagUnion) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

func (intTag) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

func (mapCase) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[map[string]string]()}
}

func (strayCase) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct {
		Other string `json:"other"`
	}]()}
}

func (retypedCase) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct {
		N string `json:"n"`
	}]()}
}

func (tagInCase) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct {
		Kind string `json:"kind"`
	}]()}
}
func (emptyCases) Cases() (string, map[string]reflect.Type) { return "kind", nil }

// Derive holds Values and Cases to what the decode can check: members that
// parse into their type, and cases whose members the union type decodes.
func TestDeriveRefusesValuesAndCases(t *testing.T) {
	body := func(t reflect.Type) func(*httpwire.Table) {
		return edit("jobs.start", func(ep *httpwire.Endpoint) { ep.Request = t })
	}
	member := func(ft reflect.Type) reflect.Type {
		return reflect.StructOf([]reflect.StructField{{Name: "V", Type: ft, Tag: `json:"v"`}})
	}
	runRefusals(t, map[string]refusal{
		"no Values":                 {body(member(reflect.TypeFor[noValues]())), []string{`row "jobs.start": type httpwire_test.noValues has Values listing no value`}},
		"a value twice":             {body(member(reflect.TypeFor[dupValues]())), []string{`type httpwire_test.dupValues has Values listing "a" twice`}},
		"a value its type refuses":  {body(member(reflect.TypeFor[longValues]())), []string{`type httpwire_test.longValues has Values listing "too long", which its type refuses`}},
		"Values on an integer":      {body(member(reflect.TypeFor[intValues]())), []string{`type httpwire_test.intValues has Values, which only a value crossing as text takes; it crosses as a number here`}},
		"a tag no member names":     {body(member(reflect.TypeFor[noTagUnion]())), []string{`type httpwire_test.noTagUnion has Cases tagged "type", which is no string member of it`}},
		"a tag that is no string":   {body(member(reflect.TypeFor[intTag]())), []string{`type httpwire_test.intTag has Cases tagged "kind", which is no string member of it`}},
		"a case that is no struct":  {body(member(reflect.TypeFor[mapCase]())), []string{`type httpwire_test.mapCase has case "a" of type map[string]string, which is no struct`}},
		"a case member not decoded": {body(member(reflect.TypeFor[strayCase]())), []string{`type httpwire_test.strayCase has case "a" with member "other", which it does not carry`}},
		"a case member retyped":     {body(member(reflect.TypeFor[retypedCase]())), []string{`type httpwire_test.retypedCase has case "a" with member "n" of type string, but it carries int64`}},
		"a case naming the tag":     {body(member(reflect.TypeFor[tagInCase]())), []string{`type httpwire_test.tagInCase has case "a" with member "kind", its tag`}},
		"no case":                   {body(member(reflect.TypeFor[emptyCases]())), []string{`type httpwire_test.emptyCases has Cases listing no case`}},
		"invalid_path among Codes": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Codes = append(ep.Codes, "invalid_path")
		}), []string{`row "jobs.start": the row's own code "invalid_path" is the binder's typed-stage refusal`}},
		"invalid_path from an owner": {edit("job.get", func(ep *httpwire.Endpoint) {
			o := jobOwner()
			o.Codes = append(o.Codes, httpwire.OwnerCode{Err: errStray, Code: "invalid_path"})
			o.Sentinels["ErrStray"] = errStray
			ep.Owners = []*httpwire.Owner{o}
		}), []string{`row "job.get": the row's own code "invalid_path" is the binder's typed-stage refusal`}},
	})
	t.Run("a plain union passes", func(t *testing.T) {
		tb := fixtureTable(t)
		body(member(reflect.TypeFor[plainUnion]()))(tb)
		if got, err := httpwire.Derive(described(tb), guardCodes); err != nil || got == nil {
			t.Errorf("Derive = %v, %v; want the table", got, err)
		}
	})
}
