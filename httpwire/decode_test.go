package httpwire_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	itemKind string
	itemNum  int64
	bigNum   int64
	label    string
	tags     []label
	// keyList is a comma list of lowercase words, parsed by its own
	// UnmarshalText, which names its own field code.
	keyList string
	// parity is an even integer, held by its own UnmarshalJSON.
	parity int64
	// shortCode is two to four bytes.
	shortCode string
)

func (itemKind) Bytes() (lo, hi int)  { return 0, 16 }
func (itemKind) Values() []string     { return []string{"book", "disc"} }
func (shortCode) Bytes() (lo, hi int) { return 2, 4 }
func (itemNum) Range() (lo, hi int64) { return 1, 100 }
func (bigNum) Range() (lo, hi int64)  { return 0, 1 << 53 }
func (label) Bytes() (lo, hi int)     { return 0, 8 }
func (tags) Count() (lo, hi int)      { return 1, 3 }
func (keyList) Bytes() (lo, hi int)   { return 0, 32 }
func (keyList) Refusal() string       { return "key_list" }
func (k *keyList) UnmarshalText(b []byte) error {
	for w := range strings.SplitSeq(string(b), ",") {
		if w == "" || strings.Trim(w, "abcdefghijklmnopqrstuvwxyz") != "" {
			return errors.New("not a comma list of lowercase words")
		}
	}
	*k = keyList(b)
	return nil
}

func (shape) Cases() (tag string, cases map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"circle": reflect.TypeFor[circleCase](), "square": reflect.TypeFor[squareCase]()}
}

func (p *parity) UnmarshalJSON(b []byte) error {
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	if n%2 != 0 {
		return errors.New("odd")
	}
	*p = parity(n)
	return nil
}

type (
	itemParams struct {
		Kind itemKind `json:"kind"`
		N    itemNum  `json:"n"`
	}
	itemQuery struct {
		Kind  *itemKind `json:"kind"`
		Keys  keyList   `json:"keys,omitempty"`
		Limit itemNum   `json:"limit"`
		Flag  bool      `json:"flag,omitempty"`
	}
	itemOut struct {
		Name string `json:"name"`
	}
	shape struct {
		Radius *int64 `json:"radius,omitempty"`
		Side   *int64 `json:"side,omitempty"`
		Type   string `json:"type"`
	}
	circleCase struct {
		Radius int64 `json:"radius"`
	}
	squareCase struct {
		Side int64 `json:"side"`
	}
	itemBody struct {
		Alias  *label           `json:"alias,omitempty"`
		Slots  map[int64]label  `json:"slots,omitempty"`
		Notes  map[string]label `json:"notes,omitempty"`
		Shape  shape            `json:"shape"`
		Name   label            `json:"name"`
		Kind   itemKind         `json:"kind"`
		Keys   keyList          `json:"keys,omitempty"`
		Tags   tags             `json:"tags"`
		N      itemNum          `json:"n"`
		Copies itemNum          `json:"copies,string"`
		Size   bigNum           `json:"size"`
		Even   parity           `json:"even,omitempty"`
		Small  int8             `json:"small,omitempty"`
		Code   shortCode        `json:"code,omitempty"`
	}
)

func decodeDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/decode.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decodeCatalog holds keyList's Refusal code, which a row taking keyList
// lists.
var decodeCatalog = mustCatalog(map[errcode.Code]httpwire.Spec{"key_list": {Status: http.StatusBadRequest, Remediation: "Send lowercase words joined by commas."}})

// decodeTable is one Public row per decoded part, so no principal option
// stands between a request and its decode.
func decodeTable() *httpwire.Table {
	keys := []errcode.Code{"key_list"}
	return &httpwire.Table{
		Prefix: "/api", Catalog: decodeCatalog, MaxBody: 512,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "items.get", Method: http.MethodGet, Path: "/items/{kind}/{n}", Summary: "Read an item", Description: "Reads one item.",
				Params: reflect.TypeFor[itemParams](), Response: reflect.TypeFor[itemOut](), Access: public,
			},
			{
				Name: "items.file", Method: http.MethodGet, Path: "/items/{kind}/{n}/file", Summary: "Download an item",
				Description: "Downloads one item's file.", Params: reflect.TypeFor[itemParams](), Kind: httpwire.Raw, ContentTypes: []string{"text/plain"},
				Access: public,
			},
			{
				Name: "items.all", Method: http.MethodGet, Path: "/items/all", Summary: "List items", Description: "Lists the items.",
				Query: reflect.TypeFor[itemQuery](), Response: reflect.TypeFor[[]itemOut](), Access: public, Codes: keys,
			},
			{
				Name: "items.holders", Method: http.MethodGet, Path: "/holders", Summary: "Read the holders",
				Description: "Reads who holds each path.", Query: reflect.TypeFor[holdersQuery](), Response: reflect.TypeFor[[]string](),
				Access: public,
			},
			{
				Name: "items.put", Method: http.MethodPost, Path: "/items/put", Summary: "Store an item", Description: "Stores one item.",
				Request: reflect.TypeFor[itemBody](), Access: public, Codes: keys,
			},
			{
				Name: "items.import", Method: http.MethodPost, Path: "/items/import", Summary: "Import an item",
				Description: "Imports one item, answering its receipt.", Request: reflect.TypeFor[itemBody](), Kind: httpwire.Raw,
				ContentTypes: []string{"text/plain"}, Access: public, Codes: keys,
			},
		},
	}
}

// decodeAPI serves decodeTable over doc, recording each handler's Call.
type decodeAPI struct {
	api    *httpwire.API
	params *itemParams
	query  *itemQuery
	held   *holdersQuery
	body   *itemBody
	raw    []byte
	file   bool
	answer string
}

func newDecodeAPI(t *testing.T, doc []byte, opts ...httpwire.Option) *decodeAPI {
	t.Helper()
	d := &decodeAPI{}
	api, err := httpwire.New(described(decodeTable()), []httpwire.Binding{
		httpwire.Bind("items.get", func(_ context.Context, c httpwire.Call[itemParams, noQ, noB, noH]) (itemOut, error) {
			d.params = &c.Params
			return itemOut{Name: cmp.Or(d.answer, "x")}, nil
		}),
		bindPartsHandler[itemParams, noQ, noB, noH]("items.file", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			d.file = true
			w.Header().Set("Content-Type", "text/plain")
		})),
		httpwire.Bind("items.all", func(_ context.Context, c httpwire.Call[noP, itemQuery, noB, noH]) ([]itemOut, error) {
			d.query = &c.Query
			return nil, nil
		}),
		httpwire.Bind("items.holders", func(_ context.Context, c httpwire.Call[noP, holdersQuery, noB, noH]) ([]string, error) {
			d.held = &c.Query
			return nil, nil
		}),
		httpwire.Bind("items.put", func(_ context.Context, c httpwire.Call[noP, noQ, itemBody, noH]) (httpwire.None, error) {
			d.body = &c.Body
			return httpwire.None{}, nil
		}),
		bindPartsHandler[noP, noQ, itemBody, noH]("items.import", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d.raw, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/plain")
		})),
	}, append([]httpwire.Option{httpwire.WithSchema(doc)}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.api = api
	return d
}

func (d *decodeAPI) ran() bool {
	return d.params != nil || d.query != nil || d.held != nil || d.body != nil || d.raw != nil || d.file
}

// fieldCodes lists an envelope's fields as sorted "path=code" pairs.
func fieldCodes(env httpwire.Envelope) []string {
	var out []string
	for _, f := range env.Fields {
		out = append(out, f.Path+"="+string(f.Code))
	}
	slices.Sort(out)
	return out
}

func TestDecodePathFields(t *testing.T) {
	t.Run("a canonical path decodes", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodGet, "/api/items/disc/100", "")
		if rec.Code != http.StatusOK || d.params == nil || *d.params != (itemParams{Kind: "disc", N: 100}) {
			t.Fatalf("answer %d, Params %+v", rec.Code, d.params)
		}
	})
	for name, path := range map[string]string{
		"a leading zero":             "/api/items/book/07",
		"a plus sign":                "/api/items/book/+7",
		"below Range":                "/api/items/book/0",
		"above Range":                "/api/items/book/101",
		"past int64":                 "/api/items/book/9223372036854775808",
		"not an integer":             "/api/items/book/x",
		"a kind outside the enum":    "/api/items/tape/7",
		"a kind over its Bytes":      "/api/items/" + strings.Repeat("b", 17) + "/7",
		"a kind of invalid UTF-8":    "/api/items/%FF/7",
		"a Raw row's bad path value": "/api/items/tape/7/file",
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodGet, path, "")
			if env := envelopeOf(t, rec); rec.Code != http.StatusNotFound || env.Code != "invalid_path" || len(env.Fields) != 0 {
				t.Errorf("answer %d %s %v, want 404 invalid_path with no fields", rec.Code, env.Code, env.Fields)
			}
			if d.ran() {
				t.Error("the handler ran")
			}
		})
	}
	t.Run("a Raw row's path is checked before its handler", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		if rec := serve(d.api, http.MethodGet, "/api/items/book/7/file", ""); rec.Code != http.StatusOK || !d.file {
			t.Errorf("answer %d, handler ran %v", rec.Code, d.file)
		}
	})
}

func TestDecodeQuery(t *testing.T) {
	t.Run("every field type decodes", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodGet, "/api/items/all?limit=5&kind=disc&flag=true&keys=ab,c", "")
		if rec.Code != http.StatusOK || d.query == nil {
			t.Fatalf("answer %d %q", rec.Code, rec.Body.String())
		}
		q := *d.query
		if q.Kind == nil || *q.Kind != "disc" || q.Limit != 5 || !q.Flag || q.Keys != "ab,c" {
			t.Errorf("Query = %+v (kind %v)", q, q.Kind)
		}
	})
	t.Run("an optional field left out stays zero", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		if rec := serve(d.api, http.MethodGet, "/api/items/all?limit=1", ""); rec.Code != http.StatusOK || d.query == nil || *d.query != (itemQuery{Limit: 1}) {
			t.Errorf("answer %d, Query %+v", rec.Code, d.query)
		}
	})
	for name, tc := range map[string]struct {
		query string
		want  []string
	}{
		"a required key missing":      {"kind=book", []string{"limit=required"}},
		"a key given twice":           {"limit=5&limit=6", []string{"limit=malformed"}},
		"an unknown key":              {"limit=5&zz=1", nil},
		"a leading zero":              {"limit=05", []string{"limit=malformed"}},
		"a plus sign":                 {"limit=+5", []string{"limit=malformed"}},
		"an empty value":              {"limit=", []string{"limit=malformed"}},
		"below Range":                 {"limit=0", []string{"limit=range"}},
		"above Range":                 {"limit=101", []string{"limit=range"}},
		"past int64":                  {"limit=99999999999999999999", []string{"limit=range"}},
		"a bool in another spelling":  {"limit=5&flag=True", []string{"flag=malformed"}},
		"a bool as a digit":           {"limit=5&flag=1", []string{"flag=malformed"}},
		"a value outside its enum":    {"limit=5&kind=tape", []string{"kind=enum"}},
		"a string over its Bytes":     {"limit=5&kind=" + strings.Repeat("b", 17), []string{"kind=range"}},
		"invalid UTF-8":               {"limit=5&kind=%FF", []string{"kind=malformed"}},
		"a text its type refuses":     {"limit=5&keys=A", []string{"keys=key_list"}},
		"a text over its Bytes":       {"limit=5&keys=" + strings.Repeat("a", 33), []string{"keys=key_list"}},
		"a query that does not parse": {"limit=5;x", nil},
		"each fault at once":          {"limit=0&flag=no&zz=1", []string{"flag=malformed", "limit=range"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodGet, "/api/items/all?"+tc.query, "")
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_query" || !slices.Equal(fieldCodes(env), tc.want) {
				t.Errorf("answer %d %s %v, want 400 bad_query %v", rec.Code, env.Code, fieldCodes(env), tc.want)
			}
			if d.ran() {
				t.Error("the handler ran")
			}
		})
	}
}

const validItem = `{"name":"a","kind":"book","n":1,"copies":"5","size":9007199254740992,"tags":["x"],"shape":{"type":"circle","radius":2}}`

// withItem answers validItem with one member set to raw, or removed when raw
// is empty.
func withItem(t *testing.T, member, raw string) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(validItem), &m); err != nil {
		t.Fatal(err)
	}
	if raw == "" {
		delete(m, member)
	} else {
		m[member] = json.RawMessage(raw)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDecodeBody(t *testing.T) {
	t.Run("a valid body decodes", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		body := withItem(t, "slots", `{"-3":"s"}`)
		body = strings.Replace(body, "{", `{"even":4,"small":-128,`, 1)
		rec := serve(d.api, http.MethodPost, "/api/items/put", body)
		if rec.Code != http.StatusNoContent || d.body == nil {
			t.Fatalf("answer %d %q", rec.Code, rec.Body.String())
		}
		b := d.body
		if b.Name != "a" || b.Kind != "book" || b.N != 1 || b.Copies != 5 || b.Size != 1<<53 || !slices.Equal(b.Tags, tags{"x"}) ||
			b.Shape.Type != "circle" || b.Shape.Radius == nil || *b.Shape.Radius != 2 || b.Slots[-3] != "s" || b.Even != 4 || b.Small != -128 {
			t.Errorf("Body = %+v", *b)
		}
	})
	t.Run("a body of exactly MaxBody bytes decodes", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		body := validItem + strings.Repeat(" ", 512-len(validItem))
		if rec := serve(d.api, http.MethodPost, "/api/items/put", body); rec.Code != http.StatusNoContent {
			t.Errorf("answer %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("a body a byte over MaxBody answers body_too_large", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		body := validItem + strings.Repeat(" ", 513-len(validItem))
		rec := serve(d.api, http.MethodPost, "/api/items/put", body)
		if env := envelopeOf(t, rec); rec.Code != http.StatusRequestEntityTooLarge || env.Code != "body_too_large" {
			t.Errorf("answer %d %s", rec.Code, env.Code)
		}
		if d.ran() {
			t.Error("the handler ran")
		}
	})
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"an empty body":                      {"", nil},
		"not JSON":                           {"{", nil},
		"two values":                         {validItem + " {}", nil},
		"not an object":                      {"[]", nil},
		"an unknown field":                   {withItem(t, "zz", "1"), []string{}},
		"a required field sent as null":      {withItem(t, "name", "null"), []string{"name=required"}},
		"a required field missing":           {withItem(t, "name", ""), []string{"name=required"}},
		"a string a byte over its Bytes":     {withItem(t, "name", `"abcdefghi"`), []string{"name=range"}},
		"a value outside its enum":           {withItem(t, "kind", `"tape"`), []string{"kind=enum"}},
		"a field of another union case":      {withItem(t, "shape", `{"type":"circle","radius":1,"side":2}`), []string{"shape.side=union"}},
		"a union tag naming no case":         {withItem(t, "shape", `{"type":"oval","radius":1}`), []string{"shape.type=union"}},
		"a ,string integer off its grammar":  {withItem(t, "copies", `"5x"`), []string{"copies=malformed"}},
		"a ,string integer over Range":       {withItem(t, "copies", `"101"`), []string{"copies=range"}},
		"a ,string integer past int64":       {withItem(t, "copies", `"99999999999999999999"`), []string{"copies=range"}},
		"an integer map key that is not one": {withItem(t, "slots", `{"x":"s"}`), []string{"slots[#1]=malformed"}},
		"an integer map key spelled -0":      {withItem(t, "slots", `{"0":"a","-0":"b"}`), []string{"slots[#2]=malformed"}},
		"an integer a unit over Range":       {withItem(t, "size", "9007199254740993"), []string{"size=range"}},
		"a fraction under integer":           {withItem(t, "n", "1.5"), []string{"n=malformed"}},
		"an integer below Range":             {withItem(t, "n", "0"), []string{"n=range"}},
		"a wrong JSON type":                  {withItem(t, "n", `"1"`), []string{"n=malformed"}},
		"a null under a Count from 1":        {withItem(t, "tags", "null"), []string{"tags=required"}},
		"too few items":                      {withItem(t, "tags", "[]"), []string{"tags=range"}},
		"too many items":                     {withItem(t, "tags", `["a","b","c","d"]`), []string{"tags=range"}},
		"an item over its Bytes":             {withItem(t, "tags", `["a","abcdefghi"]`), []string{"tags[1]=range"}},
		"a text its type refuses":            {withItem(t, "keys", `"A"`), []string{"keys=key_list"}},
		"a value its own decoder refuses":    {withItem(t, "even", "3"), []string{"even=malformed"}},
		"an int8 past its range":             {withItem(t, "small", "128"), []string{"small=range"}},
		"a text over its Bytes":              {withItem(t, "keys", `"`+strings.Repeat("a", 33)+`"`), []string{"keys=key_list"}},
		"a name in another letter case":      {strings.Replace(validItem, `"name"`, `"NAME"`, 1), []string{"name=required"}},
		"each fault at once":                 {`{"name":"abcdefghi","kind":"tape","n":0,"copies":"5","size":0,"tags":[],"shape":{"type":"square","side":1}}`, []string{"kind=enum", "n=range", "name=range", "tags=range"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
			env := envelopeOf(t, rec)
			// The wire stage refuses what is not one JSON value; the typed
			// stage refuses the rest.
			code := "invalid_body"
			if tc.want == nil && tc.body != "[]" {
				code = "bad_body"
			}
			if rec.Code != http.StatusBadRequest || string(env.Code) != code || !slices.Equal(fieldCodes(env), tc.want) {
				t.Errorf("answer %d %s %v, want 400 %s %v", rec.Code, env.Code, fieldCodes(env), code, tc.want)
			}
			if d.ran() {
				t.Error("the handler ran")
			}
		})
	}
}

// RFC 8259 section 4 leaves a repeated member name's meaning to the reader, and
// jsontext compares names after unescaping, so "\u006e" repeats "n".
func TestRepeatedMembers(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"a struct member twice":        {strings.Replace(validItem, `"shape":{"type":"circle","radius":2}`, `"shape":{"type":"circle","radius":2},"shape":{}`, 1), "shape=malformed"},
		"a scalar member twice":        {strings.Replace(validItem, `"n":1`, `"n":1,"n":2`, 1), "n=malformed"},
		"a name repeated as an escape": {strings.Replace(validItem, `"n":1`, `"n":1,"\u006e":2`, 1), "n=malformed"},
		"a map key twice":              {withItem(t, "slots", `{"1":"a","\u0031":"b"}`), "slots[1]=malformed"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_body" || !slices.Equal(fieldCodes(env), []string{tc.want}) {
				t.Errorf("answer %d %s %v, want 400 bad_body [%s]", rec.Code, env.Code, fieldCodes(env), tc.want)
			}
			if d.ran() {
				t.Errorf("the handler ran with %+v", *d.body)
			}
		})
	}
	t.Run("map keys distinct only by letter case both arrive", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodPost, "/api/items/put", withItem(t, "notes", `{"K":"a","k":"b"}`))
		if rec.Code != http.StatusNoContent || d.body == nil || d.body.Notes["K"] != "a" || d.body.Notes["k"] != "b" {
			t.Errorf("answer %d %q, notes %v", rec.Code, rec.Body.String(), d.body)
		}
	})
}

// RFC 8259 section 8.1 requires UTF-8 and section 8.2 leaves an unpaired
// surrogate escape's meaning to the reader: both are refused, not replaced.
// A member name that is no path segment names no field.
func TestBodyUTF8(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"a byte that is not UTF-8":     {withItem(t, "name", "\"a\xffb\""), []string{"name=malformed"}},
		"a lone surrogate escape":      {withItem(t, "name", `"\ud800"`), []string{"name=malformed"}},
		"a surrogate in a member name": {strings.Replace(validItem, "{", `{"\udc00":1,`, 1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_body" || !slices.Equal(fieldCodes(env), tc.want) {
				t.Errorf("answer %d %s %v, want 400 bad_body %v", rec.Code, env.Code, fieldCodes(env), tc.want)
			}
			if d.ran() {
				t.Errorf("the handler ran with %+v", *d.body)
			}
		})
	}
}

// A noncharacter is valid Unicode that encoding/json writes as it is, so a
// body holding one binds as sent, as httpserver's decoders admit it.
func TestBodyAdmitsNoncharacters(t *testing.T) {
	for name, tc := range map[string]struct {
		body       string
		name, note string
	}{
		"literal U+FDD0":            {withItem(t, "name", "\"a\xEF\xB7\x90\""), "a\uFDD0", ""},
		"escaped U+FDEF":            {withItem(t, "name", `"\uFDEF"`), "\uFDEF", ""},
		"escaped U+FFFE and U+FFFF": {withItem(t, "name", `"\uFFFE\uFFFF"`), "\uFFFE\uFFFF", ""},
		"a plane's last code point": {withItem(t, "name", `"\ud83f\udfff"`), "\U0001FFFF", ""},
		"in a map key":              {withItem(t, "notes", `{"\uFFFE":"v"}`), "a", "\uFFFE"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body)
			if rec.Code != http.StatusNoContent || d.body == nil {
				t.Fatalf("answer %d %q, want 204", rec.Code, rec.Body.String())
			}
			if string(d.body.Name) != tc.name || tc.note != "" && d.body.Notes[tc.note] != "v" {
				t.Errorf("bound name %q notes %v, want %q and key %q", d.body.Name, d.body.Notes, tc.name, tc.note)
			}
		})
	}
	t.Run("an answer holding one binds when sent back", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		d.answer = "a\uFDD0\uFFFF"
		rec := serve(d.api, http.MethodGet, "/api/items/book/1", "")
		var out itemOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Name != d.answer {
			t.Fatalf("answer %d %q, decoded %q (%v)", rec.Code, rec.Body.String(), out.Name, err)
		}
		name, err := json.Marshal(out.Name)
		if err != nil {
			t.Fatal(err)
		}
		if rec := serve(d.api, http.MethodPost, "/api/items/put", withItem(t, "name", string(name))); rec.Code != http.StatusNoContent || d.body == nil || string(d.body.Name) != d.answer {
			t.Errorf("sent back: answer %d %q, bound %v", rec.Code, rec.Body.String(), d.body)
		}
	})
}

func TestDecodeHandsARawRowItsCheckedBody(t *testing.T) {
	t.Run("a valid body reaches the handler whole", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		if rec := serve(d.api, http.MethodPost, "/api/items/import", validItem); rec.Code != http.StatusOK || string(d.raw) != validItem {
			t.Errorf("answer %d, the handler read %q", rec.Code, d.raw)
		}
	})
	t.Run("a refused body runs no handler", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		rec := serve(d.api, http.MethodPost, "/api/items/import", withItem(t, "kind", `"tape"`))
		if env := envelopeOf(t, rec); env.Code != "invalid_body" || !slices.Equal(fieldCodes(env), []string{"kind=enum"}) || d.ran() {
			t.Errorf("answer %d %s %v, handler ran %v", rec.Code, env.Code, fieldCodes(env), d.ran())
		}
	})
}

// A body the binder decodes is JSON (RFC 8259 section 11), so a request
// naming another media type, or none, answers 415 before the body is read;
// a Raw row that reads its own body takes whatever type it is sent.
func TestBodyMediaTypeRefusals(t *testing.T) {
	post := func(api http.Handler, target, body, ct string) *httptest.ResponseRecorder {
		r := gatedRequest(http.MethodPost, target, strings.NewReader(body))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, gated(r))
		return rec
	}
	for name, ct := range map[string]string{
		"text/plain":                   "text/plain",
		"a form":                       "application/x-www-form-urlencoded",
		"no Content-Type":              "",
		"another charset":              "application/json; charset=latin1",
		"an unparsable type":           "application/json; charset",
		"a type the JSON one prefixes": "application/jsonl",
		"a structured suffix":          "application/json-patch+json",
	} {
		for _, target := range []string{"/api/items/put", "/api/items/import"} {
			t.Run(name+" "+target, func(t *testing.T) {
				d := newDecodeAPI(t, decodeDoc(t))
				rec := post(d.api, target, validItem, ct)
				if env := envelopeOf(t, rec); rec.Code != http.StatusUnsupportedMediaType || env.Code != "unsupported_media_type" || d.ran() {
					t.Errorf("answer %d %s, handler ran %v; want 415 unsupported_media_type and no run", rec.Code, env.Code, d.ran())
				}
			})
		}
	}
	for name, ct := range map[string]string{
		"application/json":  "application/json",
		"another case":      "Application/JSON",
		"utf-8":             "application/json; charset=utf-8",
		"UTF-8":             "application/json; charset=UTF-8",
		"another parameter": "application/json; v=1",
	} {
		t.Run("passes "+name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			if rec := post(d.api, "/api/items/put", validItem, ct); rec.Code != http.StatusNoContent || d.body == nil {
				t.Errorf("answer %d %q, want the body decoded", rec.Code, rec.Body)
			}
		})
	}
	t.Run("an empty JSON body is still a missing body", func(t *testing.T) {
		d := newDecodeAPI(t, decodeDoc(t))
		if env := envelopeOf(t, post(d.api, "/api/items/put", "", "application/json")); env.Code != "bad_body" || len(env.Fields) != 0 || env.Message != "the body is empty" {
			t.Errorf("answered %s %q %v, want bad_body, the body is empty, with no field", env.Code, env.Message, fieldCodes(env))
		}
	})
	t.Run("a bytes body on a Raw row", func(t *testing.T) {
		api, runs := rawWriteAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write([]byte("zip"))
		})
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, exportUpload("plain"))
		if rec.Code != http.StatusOK || *runs != 1 {
			t.Errorf("answer %d %q after %d runs, want the handler run", rec.Code, rec.Body, *runs)
		}
	})
	t.Run("before the idempotency key", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		r := kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, "")
		r.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		kf.api.ServeHTTP(rec, r)
		if codeOf(t, rec) != "unsupported_media_type" || kf.runsOf("jobs.quick") != 0 {
			t.Errorf("a keyless text/plain request answered %s after %d runs, want unsupported_media_type", codeOf(t, rec), kf.runsOf("jobs.quick"))
		}
	})
}

// openItemDoc is the decode document stating none of the types' bounds,
// with the body open.
func openItemDoc(t *testing.T) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(decodeDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	plainInt := map[string]any{"type": "integer"}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	body := schemas["ItemBody"].(map[string]any)
	props := body["properties"].(map[string]any)
	props["name"] = map[string]any{"type": "string"}
	props["size"], props["small"] = plainInt, plainInt
	props["tags"] = map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"type": "string"}}
	paths := doc["paths"].(map[string]any)
	paths["/api/items/{kind}/{n}"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)[1].(map[string]any)["schema"] = plainInt
	for _, p := range paths["/api/items/all"].(map[string]any)["get"].(map[string]any)["parameters"].([]any) {
		if p.(map[string]any)["name"] == "limit" {
			p.(map[string]any)["schema"] = plainInt
		}
	}
	plain, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// TestDecodeHoldsBoundsAnyDocumentLacks serves a document that states none
// of the types' bounds and leaves the body open: the decode refuses on its
// own.
func TestDecodeHoldsBoundsAnyDocumentLacks(t *testing.T) {
	plain := openItemDoc(t)
	for name, tc := range map[string]struct {
		member, raw, want string
	}{
		"Bytes":                       {"name", `"abcdefghi"`, "name=range"},
		"Range":                       {"size", "9007199254740993", "size=range"},
		"Count":                       {"tags", "[]", "tags=range"},
		"a null under a Count from 1": {"tags", "null", "tags=required"},
		"an item's Bytes":             {"tags", `["abcdefghi"]`, "tags[0]=range"},
		"an int8 past its kind":       {"small", "300", "small=range"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, plain)
			rec := serve(d.api, http.MethodPost, "/api/items/put", withItem(t, tc.member, tc.raw))
			if env := envelopeOf(t, rec); env.Code != "invalid_body" || !slices.Equal(fieldCodes(env), []string{tc.want}) {
				t.Errorf("answer %d %s %v, want invalid_body [%s]", rec.Code, env.Code, fieldCodes(env), tc.want)
			}
		})
	}
	t.Run("an unknown field", func(t *testing.T) {
		rec := serve(newDecodeAPI(t, plain).api, http.MethodPost, "/api/items/put", withItem(t, "zz", "1"))
		if env := envelopeOf(t, rec); env.Code != "invalid_body" || len(env.Fields) != 0 || strings.Contains(rec.Body.String(), "zz") {
			t.Errorf("answer %d %s, want invalid_body that does not repeat the name", rec.Code, rec.Body)
		}
	})
	t.Run("a query value's Range", func(t *testing.T) {
		d := newDecodeAPI(t, plain)
		rec := serve(d.api, http.MethodGet, "/api/items/all?limit=101", "")
		if env := envelopeOf(t, rec); env.Code != "bad_query" || !slices.Equal(fieldCodes(env), []string{"limit=range"}) {
			t.Errorf("answer %d %s %v, want bad_query [limit=range]", rec.Code, env.Code, fieldCodes(env))
		}
	})
	for _, n := range []string{"0", "101"} {
		t.Run("a path value's Range "+n, func(t *testing.T) {
			d := newDecodeAPI(t, plain)
			if rec := serve(d.api, http.MethodGet, "/api/items/book/"+n, ""); rec.Code != http.StatusNotFound || d.ran() {
				t.Errorf("answer %d, handler ran %v", rec.Code, d.ran())
			}
		})
	}
}

// TestBodyRefusalsNameNoGoInternals sends bodies whose decode fails in
// encoding/json, in a type's own decoder and in the schema check: no
// refusal's text names the server's Go types or a decoder's own error.
func TestBodyRefusalsNameNoGoInternals(t *testing.T) {
	internals := []string{"Go ", "struct", "json", "itemBody", "httpwire", "cannot unmarshal", "invalid character", "unexpected", "odd", "comma list"}
	closed, open := decodeDoc(t), openItemDoc(t)
	for name, tc := range map[string]struct {
		doc  []byte
		body string
	}{
		"a string under an integer":         {closed, withItem(t, "n", `"1"`)},
		"an object under a list":            {closed, withItem(t, "tags", `{}`)},
		"a text its type refuses":           {closed, withItem(t, "keys", `"A"`)},
		"a value its own decoder refuses":   {closed, withItem(t, "even", "3")},
		"a syntax error":                    {closed, `{"name":}`},
		"a cut body":                        {closed, `{"name":"a"`},
		"two values":                        {closed, validItem + " {}"},
		"past a Go type the document lacks": {open, withItem(t, "small", "300")},
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(newDecodeAPI(t, tc.doc).api, http.MethodPost, "/api/items/put", tc.body)
			env := envelopeOf(t, rec)
			if env.Code != "bad_body" && env.Code != "invalid_body" {
				t.Fatalf("answer %d %s %v, want bad_body or invalid_body", rec.Code, env.Code, env.Fields)
			}
			text := env.Message
			for _, f := range env.Fields {
				text += " | " + f.Message
			}
			for _, word := range internals {
				if strings.Contains(text, word) {
					t.Errorf("refusal %q names %q", text, word)
				}
			}
		})
	}
}

// TestBodyDecoderErrorIsLoggedAtDebug names the decoder's error by its Go
// type, never its text, in a DEBUG line naming the row.
func TestBodyDecoderErrorIsLoggedAtDebug(t *testing.T) {
	for name, tc := range map[string]struct{ body, text string }{
		"the JSON decoder's refusal": {withItem(t, "n", `"1"`), "error_type=*json.UnmarshalTypeError"},
		"a type's own decoder":       {withItem(t, "even", "3"), "error_type=*errors.errorString"},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &logSink{}
			d := newDecodeAPI(t, decodeDoc(t), httpwire.WithLogger(slog.New(sink)))
			if rec := serve(d.api, http.MethodPost, "/api/items/put", tc.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("answer %d %s", rec.Code, rec.Body)
			}
			if !sink.has("DEBUG", "row=items.put", tc.text) {
				t.Errorf("no DEBUG line naming the row and %q: %q", tc.text, sink.all())
			}
		})
	}
	t.Run("an accepted body logs nothing", func(t *testing.T) {
		sink := &logSink{}
		d := newDecodeAPI(t, decodeDoc(t), httpwire.WithLogger(slog.New(sink)))
		if rec := serve(d.api, http.MethodPost, "/api/items/put", validItem); rec.Code != http.StatusNoContent || len(sink.all()) != 0 {
			t.Errorf("answer %d, lines %q", rec.Code, sink.all())
		}
	})
}

type (
	// pathsBody nests itself under a and child, so a body reaches any depth.
	pathsBody struct {
		Custom     map[string]label `json:"custom,omitempty"`
		A          *pathsBody       `json:"a,omitempty"`
		Child      *pathsBody       `json:"child,omitempty"`
		Expiration *itemNum         `json:"expirationTime,omitempty"`
		N          itemNum          `json:"n,omitempty"`
	}
	pathsQuery struct {
		N itemNum `json:"n,omitempty"`
	}
	pathsHeaders struct {
		Env envTag `header:"X-Env,omitempty"`
	}
)

// pathsAPI serves one row per decoded part under its own Public table.
func pathsAPI(t *testing.T) http.Handler {
	t.Helper()
	tb := &httpwire.Table{
		Prefix: "/api", Catalog: builtins,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "paths.put", Method: http.MethodPost, Path: "/paths/put", Summary: "Store paths", Description: "Stores a tree.",
				Request: reflect.TypeFor[pathsBody](), MaxBody: 16 << 10, Access: public,
			},
			{
				Name: "paths.get", Method: http.MethodGet, Path: "/paths", Summary: "List paths", Description: "Lists the paths.",
				Query: reflect.TypeFor[pathsQuery](), Response: reflect.TypeFor[itemOut](), Access: public,
			},
			{
				Name: "paths.env", Method: http.MethodGet, Path: "/paths/env", Summary: "Read the env", Description: "Reads the env.",
				Headers: reflect.TypeFor[pathsHeaders](), Response: reflect.TypeFor[itemOut](), Access: public,
			},
		},
	}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("paths.put", func(context.Context, httpwire.Call[noP, noQ, pathsBody, noH]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
		httpwire.Bind("paths.get", func(context.Context, httpwire.Call[noP, pathsQuery, noB, noH]) (itemOut, error) {
			return itemOut{}, nil
		}),
		httpwire.Bind("paths.env", func(context.Context, httpwire.Call[noP, noQ, noB, pathsHeaders]) (itemOut, error) {
			return itemOut{}, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// nested is depth objects, each the member name of the next, around leaf.
func nested(name string, depth int, leaf string) string {
	return strings.Repeat(`{"`+name+`":`, depth) + leaf + strings.Repeat("}", depth)
}

// The binder builds each field's path in errcode's grammar: a refusal of the whole body, query or header names no field, a
// map key is an element, a key that cannot be one is reported on the map
// member, and a field whose path is out of the grammar or over 4096 bytes is
// left out while the error's own code still answers. Read from the wire.
func TestBinderFieldPaths(t *testing.T) {
	api := pathsAPI(t)
	deep := strings.Repeat("a.", 599) + "a"
	for name, tc := range map[string]struct {
		method, target, body string
		header               []string
		code                 string
		want                 []string
	}{
		"an empty body":                       {method: http.MethodPost, body: "", code: "bad_body"},
		"not one JSON value":                  {method: http.MethodPost, body: "[1]{}", code: "bad_body"},
		"a member out of the segment grammar": {method: http.MethodPost, body: `{"q-key":1}`, code: "invalid_body"},
		"a camelCase member keeps its case":   {method: http.MethodPost, body: `{"expirationTime":0}`, code: "invalid_body", want: []string{"expirationTime=range"}},
		"a map key as an element":             {method: http.MethodPost, body: `{"custom":{"host.x":1}}`, code: "invalid_body", want: []string{"custom[#1]=malformed"}},
		"a key that cannot be an element":     {method: http.MethodPost, body: `{"custom":{"a]b":1}}`, code: "invalid_body", want: []string{"custom[#1]=malformed"}},
		"an invalid-UTF-8 key":                {method: http.MethodPost, body: "{\"custom\":{\"\xff\":\"x\"}}", code: "bad_body", want: []string{"custom[#1]=malformed"}},
		"a dotted key named twice":            {method: http.MethodPost, body: `{"custom":{"host.x":"a","host.x":"b"}}`, code: "bad_body", want: []string{"custom[#2]=malformed"}},
		"a 1,199-byte path":                   {method: http.MethodPost, body: nested("a", 599, `{"a":5}`), code: "invalid_body", want: []string{deep + "=malformed"}},
		"a path over 4096 bytes beside a short one": {
			method: http.MethodPost, body: `{"n":0,"child":` + nested("child", 820, `{"n":0}`) + "}", code: "invalid_body", want: []string{"n=range"},
		},
		"a query that does not parse":  {method: http.MethodGet, target: "/api/paths?n=5;x", code: "bad_query"},
		"a query key out of grammar":   {method: http.MethodGet, target: "/api/paths?q-key=1", code: "bad_query"},
		"a header refusal":             {method: http.MethodGet, target: "/api/paths/env", header: []string{"X-Env", "ABCD"}, code: "bad_header"},
		"a query value keeps its path": {method: http.MethodGet, target: "/api/paths?n=0", code: "bad_query", want: []string{"n=range"}},
	} {
		t.Run(name, func(t *testing.T) {
			target := tc.target
			if target == "" {
				target = "/api/paths/put"
			}
			rec := answer(api, request(tc.method, target, tc.body, tc.header...))
			var env struct {
				Code   string `json:"code"`
				Fields []struct {
					Path string `json:"path"`
					Code string `json:"code"`
				} `json:"fields"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("answer %d %q: %v", rec.Code, rec.Body, err)
			}
			var got []string
			for _, f := range env.Fields {
				got = append(got, f.Path+"="+f.Code)
			}
			if rec.Code != http.StatusBadRequest || env.Code != tc.code || !slices.Equal(got, tc.want) {
				t.Errorf("answer %d %s %.200q, want 400 %s %q", rec.Code, env.Code, got, tc.code, tc.want)
			}
		})
	}
}
