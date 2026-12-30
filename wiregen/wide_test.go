package wiregen_test

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"github.com/cplieger/go/wiregen/v3/testdata/wide"
)

// The expected values here come from ECMA-262's Number.MAX_SAFE_INTEGER,
// encoding/json's ,string rule and httpwire's binder, never from wiregen's
// output.

const (
	widePkg  = "github.com/cplieger/go/wiregen/v3/testdata/wide"
	maxSafe  = "9007199254740991"
	pastSafe = "9007199254740993"
)

func wideBindings(answer wide.Counter) []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("counters.get", func(context.Context, httpwire.Call[none, none, none, none]) (wide.Counter, error) {
			return answer, nil
		}),
		httpwire.Bind("items.put", func(_ context.Context, c httpwire.Call[none, none, wide.Item, none]) (wide.Item, error) {
			return c.Body, nil
		}),
		httpwire.Bind("counter.get", func(_ context.Context, c httpwire.Call[wide.CounterKey, wide.CounterSince, none, none]) (wide.Counter, error) {
			id, err := strconv.ParseUint(string(c.Params.ID), 10, 64)
			if err != nil {
				return wide.Counter{}, &httpwire.Error{Code: "not_found"}
			}
			return wide.Counter{UBig: id}, nil
		}),
		stub[none, none, wide.Order, wide.Counter]("orders.place"),
		httpwire.Bind("slots.put", func(_ context.Context, c httpwire.Call[none, none, wide.Slots, none]) (wide.Slots, error) {
			return c.Body, nil
		}),
		httpwire.Bind("tallies.put", func(_ context.Context, c httpwire.Call[none, none, wide.Tally, none]) (wide.Tally, error) {
			return c.Body, nil
		}),
	}
}

func wideRegistry(t *testing.T) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(wide.Table(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return tableRegistry(t, d)
}

// send answers h's response to method on path with body.
func send(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestWideIntegers: past ±(2^53 - 1), the maximum safe integer (ECMA-262
// Number.MAX_SAFE_INTEGER), a JavaScript number no longer holds every
// integer exactly, so an integer member whose Range passes it is refused
// unless ,string sends it as decimal text, and one with no Range is held
// to it.
func TestWideIntegers(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		// int, uint and uintptr are 64 bits here (https://go.dev/ref/spec#Numeric_types).
		t.Setenv("GOARCH", "amd64")
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[wide.Unbounded]()}
		_, err := r.typesFile(t.Context())
		if err == nil {
			t.Fatal("Generate accepted integers past ±(2^53 - 1)")
		}
		for _, path := range []string{"I64", "U64", "I", "U", "P", "Ptr", "List: element", "Values: map value", "Wide"} {
			t.Run(strings.ReplaceAll(path, ": ", "-"), func(t *testing.T) {
				reason := widePkg + ".Unbounded." + path + ": can pass ±(2^53 - 1)"
				if got, want := strings.Contains(err.Error(), reason), path == "Wide"; got != want {
					t.Errorf("error contains %q: %v, want %v:\n%v", reason, got, want, err)
				}
			})
		}
	})
	t.Run("a constant", func(t *testing.T) {
		if strconv.IntSize == 32 {
			t.Skip("an int holds no value past 2^53 - 1 here")
		}
		past := int64(1)<<53 + 1
		r := newTestRegistry()
		r.Constants = []wiregen.Const{{TSName: "SAFE", Value: int(past - 2)}, {TSName: "PAST", Value: int(past)}, {TSName: "BELOW", Value: -int(past)}}
		_, err := r.constantsFile(t.Context())
		for _, name := range []string{"PAST", "BELOW"} {
			if want := `constant "` + name + `" with value`; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Generate = %v, want it to refuse %s", err, name)
			}
		}
		if err != nil && strings.Contains(err.Error(), `"SAFE"`) {
			t.Errorf("Generate refused 2^53 - 1: %v", err)
		}
	})
	r := wideRegistry(t)
	doc := mustGen(t, r.openapiFile)
	counter := component(t, doc, "Counter")
	for _, tc := range []struct{ name, member, want string }{
		{"bounded", "id", `{"maximum":` + maxSafe + `,"minimum":-` + maxSafe + `,"type":"integer"}`},
		{"string int64", "big", `{"pattern":` + strconv.Quote(httpwire.PatternJSONInt) + `,"type":"string"}`},
		{"string uint64", "ubig", `{"pattern":` + strconv.Quote(httpwire.PatternJSONUint) + `,"type":"string"}`},
	} {
		t.Run(tc.name+" schema", func(t *testing.T) {
			if got := prop(t, counter, tc.member); got != tc.want {
				t.Errorf("%s schema = %s, want %s", tc.member, got, tc.want)
			}
		})
	}
	t.Run("string members are TS strings", func(t *testing.T) {
		types := mustGen(t, r.typesFile)
		for _, want := range []string{"big: string;", "ubig: string;", "id: number;"} {
			if !strings.Contains(types, want) {
				t.Errorf("types.gen.ts has no %q:\n%s", want, types)
			}
		}
	})
	served := wide.Counter{ID: 1<<53 - 1, Big: 1<<53 + 1, UBig: math.MaxUint64}
	api := startAPI(t, wide.Table(), wideBindings(served), []byte(doc))
	answer := answerOf(t, api, "/api/counters")
	if answer.Code != http.StatusOK {
		t.Fatalf("counters.get answered %d %s", answer.Code, answer.Body)
	}
	written := strings.TrimSpace(answer.Body.String())
	with := func(member, raw string) string {
		m := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(written), &m); err != nil {
			t.Fatal(err)
		}
		m[member] = json.RawMessage(raw)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct{ name, body, want string }{
		{"the binder's answer", written, `{"big":"` + pastSafe + `","ubig":"18446744073709551615","id":` + maxSafe + `}`},
		{"id at -(2^53-1)", with("id", "-"+maxSafe), `"id":-` + maxSafe},
		{"id past 2^53-1", with("id", pastSafe), "$.counter.id: expected an integer from -" + maxSafe + " to " + maxSafe},
		{"id past -(2^53-1)", with("id", "-"+pastSafe), "$.counter.id: expected an integer from -" + maxSafe},
		{"id a fraction", with("id", "1.5"), "$.counter.id: expected an integer"},
		{"big not decimal", with("big", `"12a"`), "$.counter.big: expected a match of"},
		{"big a leading zero", with("big", `"012"`), "$.counter.big: expected a match of"},
		{"big a number", with("big", "5"), "$.counter.big"},
		{"ubig negative", with("ubig", `"-1"`), "$.counter.ubig: expected a match of"},
	}
	bodies := make([]string, 0, len(cases))
	for _, c := range cases {
		bodies = append(bodies, c.body)
	}
	got := decodeResults(t, r, "decodeCounter", bodies)
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(got[i], c.want) {
				t.Errorf("decodeCounter(%s) = %q, want %q", c.body, got[i], c.want)
			}
		})
	}
}

// TestWideURLArguments: httpwire holds a path or query integer to
// ±(2^53 - 1), so a full-width id crosses a URL as decimal text, a string type
// with Bytes, which the document states and the binder reads as sent.
func TestWideURLArguments(t *testing.T) {
	t.Run("a uint64 path value ends at 2^53 - 1", func(t *testing.T) {
		tbl := wide.Table()
		for i := range tbl.Endpoints {
			if tbl.Endpoints[i].Name == "counter.get" {
				tbl.Endpoints[i].Params, tbl.Endpoints[i].Query = reflect.TypeFor[wide.WideKey](), nil
			}
		}
		d, err := httpwire.Derive(tbl, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := tableRegistry(t, d)
		if got := paramSchema(t, mustGen(t, r.openapiFile), "path id"); got != wholeUnsigned {
			t.Errorf("id schema = %s, want %s", got, wholeUnsigned)
		}
		want := `id: fc.bigInt({ min: globalThis.BigInt("0"), max: globalThis.BigInt("` + maxSafe + `") }).map(globalThis.String),`
		if arbs := mustGen(t, r.arbitrariesFile); !strings.Contains(arbs, want) {
			t.Errorf("arbitraries.gen.ts has no %s", want)
		}
	})
	doc := mustGen(t, wideRegistry(t).openapiFile)
	get := operationOf(decodeDoc(t, doc), &httpwire.Endpoint{Name: "counter.get", Method: http.MethodGet})
	for _, p := range get["parameters"].([]any) {
		if got := mustJSON(t, obj(p)["schema"]); got != `{"maxLength":20,"type":"string","x-max-bytes":20,"x-min-bytes":1}` {
			t.Errorf("parameter %v schema %s, want a 1 to 20 byte string", obj(p)["name"], got)
		}
	}
	api := startAPI(t, wide.Table(), wideBindings(wide.Counter{}), []byte(doc))
	for _, id := range []string{"42", "18446744073709551615"} {
		w := answerOf(t, api, "/api/counters/"+id+"?after="+id)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ubig":"`+id+`"`) {
			t.Errorf("GET /api/counters/%s?after=%s answered %d %s, want 200 naming it", id, id, w.Code, w.Body)
		}
	}
	if w := answerOf(t, api, "/api/counters/123456789012345678901?after=1"); w.Code == http.StatusOK {
		t.Errorf("a 21-byte id answered 200, want a refusal")
	}
}

// TestDirectionalObjects: the binder refuses a request member its struct
// lacks, so a request object is closed, and a client reading a newer server
// meets members it does not know, so an answer object is open. A type that
// crosses both ways gets a component for each.
func TestDirectionalObjects(t *testing.T) {
	r := wideRegistry(t)
	doc := mustGen(t, r.openapiFile)
	d := decodeDoc(t, doc)
	schemas := obj(obj(d["components"])["schemas"])
	for _, tc := range []struct {
		component string
		open      bool
		refs      map[string]string // member: the component its schema names
	}{
		{"Item", true, map[string]string{"tags": "Tag"}},
		{"ItemInput", false, map[string]string{"tags": "TagInput"}},
		{"Tag", true, nil},
		{"TagInput", false, nil},
		{"Order", false, map[string]string{"tag": "TagInput"}},
		{"Counter", true, nil},
	} {
		t.Run(tc.component, func(t *testing.T) {
			s := obj(schemas[tc.component])
			if s == nil {
				t.Fatalf("no component %s; components: %v", tc.component, slices.Sorted(maps.Keys(schemas)))
			}
			if got := s["additionalProperties"]; got != tc.open {
				t.Errorf("%s additionalProperties = %v, want %v", tc.component, got, tc.open)
			}
			for member, want := range tc.refs {
				p := obj(obj(s["properties"])[member])
				if items := obj(p["items"]); items != nil {
					p = items
				}
				if got := refName(p); got != want {
					t.Errorf("%s.%s names %q, want %q", tc.component, member, got, want)
				}
			}
		})
	}
	for _, name := range []string{"OrderInput", "CounterInput"} {
		t.Run("no "+name, func(t *testing.T) {
			if schemas[name] != nil {
				t.Errorf("%s crosses one way, but the document has %s", strings.TrimSuffix(name, "Input"), name)
			}
		})
	}
	put := operationOf(d, &httpwire.Endpoint{Name: "items.put", Method: http.MethodPost})
	t.Run("items.put names each direction's form", func(t *testing.T) {
		req := obj(obj(obj(obj(put["requestBody"])["content"])["application/json"])["schema"])
		resp := obj(obj(obj(obj(obj(put["responses"])["200"])["content"])["application/json"])["schema"])
		if refName(req) != "ItemInput" || refName(resp) != "Item" {
			t.Errorf("items.put request %v, answer %v, want ItemInput and Item", req, resp)
		}
	})
	api := startAPI(t, wide.Table(), wideBindings(wide.Counter{}), []byte(doc))
	for _, tc := range []struct{ name, body, says string }{
		{"an unknown member", `{"name":"a","tags":[],"color":1}`, "it takes name and tags"},
		{"an unknown nested member", `{"name":"a","tags":[{"label":"x","color":1}]}`, `"path":"tags[0]","code":"unknown"`},
	} {
		t.Run("the binder refuses "+tc.name, func(t *testing.T) {
			w := send(t, api, http.MethodPost, "/api/items/put", tc.body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.says) {
				t.Errorf("POST %s answered %d %s, want 400 saying %s", tc.body, w.Code, w.Body, tc.says)
			}
		})
	}
	echoed := send(t, api, http.MethodPost, "/api/items/put", `{"name":"a","tags":[{"label":"x"}]}`)
	if echoed.Code != http.StatusOK {
		t.Fatalf("items.put answered %d %s", echoed.Code, echoed.Body)
	}
	newer := strings.Replace(strings.TrimSpace(echoed.Body.String()), `"label":"x"`, `"label":"x","color":1`, 1)
	newer = strings.TrimSuffix(newer, "}") + `,"since":2}`
	got := decodeResults(t, r, "decodeItem", []string{newer})
	t.Run("the client reads an answer with members it does not know", func(t *testing.T) {
		if want := `{"name":"a","tags":[{"label":"x"}]}`; got[0] != want {
			t.Errorf("decodeItem(%s) = %q, want %q", newer, got[0], want)
		}
	})
}

// TestAnErrorBodyPassesItsStatusAlone holds a validator to the narrowing
// beside a reference: the codes of the status, and no detail.
func TestAnErrorBodyPassesItsStatusAlone(t *testing.T) {
	doc := mustGen(t, tableRegistry(t, derivedTable(t)).openapiFile)
	s := compiled(t, doc, "#/paths/~1api~1events/get/responses/401/content/application~1json/schema")
	for name, c := range map[string]struct {
		body string
		ok   bool
	}{
		"its own code":           {`{"code":"auth_required","message":"m","remediation":"r","request_id":"1"}`, true},
		"a member added later":   {`{"code":"auth_required","message":"m","remediation":"r","request_id":"1","later":1}`, true},
		"a code of another one":  {`{"code":"internal_error","message":"m","remediation":"r","request_id":"1"}`, false},
		"a detail it has not":    {`{"code":"auth_required","message":"m","remediation":"r","request_id":"1","detail":{}}`, false},
		"a required member gone": {`{"code":"auth_required","remediation":"r","request_id":"1"}`, false},
	} {
		if err := validates(t, s, c.body); (err == nil) != c.ok {
			t.Errorf("%s: validating %s = %v, want it to pass: %v", name, c.body, err, c.ok)
		}
	}
}

// TestEnvelopePerStatus: each error status a row answers refers to the
// envelope and narrows its code to the ones it can carry.
func TestEnvelopePerStatus(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	if env := plainEnvelope(t, doc); env["additionalProperties"] != true || obj(obj(env["properties"])["code"])["type"] != "string" {
		t.Errorf("the envelope = %v, want an open answer with a text as its code", env)
	}
	for _, ep := range tableRows(d) {
		for key, resp := range obj(operationOf(doc, &ep)["responses"]) {
			status, _ := strconv.Atoi(key)
			if status < 400 || detailedStatus(d, &ep, status) {
				continue // TestErrorDetailDocument holds a detailed status's oneOf
			}
			t.Run(ep.Name+" "+key, func(t *testing.T) {
				s := obj(obj(obj(obj(resp)["content"])["application/json"])["schema"])
				if s["$ref"] != "#/components/schemas/Envelope" {
					t.Fatalf("schema = %v, want a reference to the envelope", s)
				}
				var want []any
				for _, c := range ep.Errors {
					if spec, _ := d.Catalog.Lookup(c); spec.Status == status {
						want = append(want, string(c))
					}
				}
				code := obj(obj(s["properties"])["code"])
				if enum, _ := code["enum"].([]any); !slices.Equal(enum, want) {
					t.Errorf("code = %v, want an enum of %v", code, want)
				}
			})
		}
	}
	tbl := table.Table()
	p := newProduct()
	api, err := httpwire.New(tbl, p.bindings(), append(p.options(t), httpwire.WithSchema(generatedDoc(t, tbl, table.GuardCodes)))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	served := tableDoc(t, derive(t, table.Table()))
	var bodies []string
	answers := []struct {
		name, method, path, body, code string
		status                         int
	}{
		{"an unknown member", http.MethodPost, "/api/users/register", `{"bogus":1}`, "invalid_body", http.StatusBadRequest},
		{"a method the path does not take", http.MethodPatch, "/api/users/register", `{}`, "method_not_allowed", http.StatusMethodNotAllowed},
	}
	for _, a := range answers {
		req := httptest.NewRequestWithContext(httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}), a.method, a.path, strings.NewReader(a.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		var env struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s answered %d %s", a.name, w.Code, w.Body)
		}
		if a.code != "" && (w.Code != a.status || env.Code != a.code) {
			t.Errorf("%s answered %d %s, want %d %s", a.name, w.Code, w.Body, a.status, a.code)
		}
		if a.status == http.StatusMethodNotAllowed && w.Header().Get("Allow") != http.MethodPost {
			t.Errorf("%s answered Allow %q, want POST", a.name, w.Header().Get("Allow"))
		}
		t.Run("the binder's answer to "+a.name+" is in its status's enum", func(t *testing.T) {
			register := operationOf(served, &httpwire.Endpoint{Name: "users.register", Method: http.MethodPost})
			schema := obj(obj(obj(obj(obj(register["responses"])[strconv.Itoa(w.Code)])["content"])["application/json"])["schema"])
			s := obj(obj(schema["properties"])["code"])
			if enum, _ := s["enum"].([]any); !slices.Contains(enum, any(env.Code)) {
				t.Errorf("%d %s: code %q is not in the status's enum %v", w.Code, w.Body, env.Code, s["enum"])
			}
		})
		bodies = append(bodies, w.Body.String())
	}
	got := decodeVerdicts(t, tableRegistry(t, d), "decodeEnvelope", bodies)
	for i, a := range answers {
		t.Run("the client decodes the answer to "+a.name, func(t *testing.T) {
			if got[i] != "ok" {
				t.Errorf("decodeEnvelope(%s) = %q, want ok", bodies[i], got[i])
			}
		})
	}
}

// TestWideTextIntegers: a ,string integer is decimal text a JavaScript
// string holds whole, so the client checks its spelling and its Go kind's
// range (a signed one's Range too) when it decodes and before it sends,
// and the binder refuses the same values; wide collections cross through
// an element type of their own.
func TestWideTextIntegers(t *testing.T) {
	const (
		u64Max  = "18446744073709551615"
		u64Past = "18446744073709551616"
		i64Min  = "-9223372036854775808"
		i64Past = "-9223372036854775809"
		dayMax  = "1152921504606846976"
		dayPast = "1152921504606846977"
	)
	tally := func(big, ubig, day, elem string) string {
		return `{"values":{"a":{"v":"` + elem + `"}},"list":[{"v":"` + elem + `"}],"big":"` + big + `","ubig":"` + ubig + `","day":"` + day + `"}`
	}
	cases := []struct {
		name, body string
		ok         bool
	}{
		{"every extreme", tally(i64Min, u64Max, dayMax, u64Max), true},
		{"the lowest values", tally("9223372036854775807", "0", "-"+dayMax, "0"), true},
		{"int64 one below its kind", tally(i64Past, "0", "0", "0"), false},
		{"uint64 one past its kind", tally("0", u64Past, "0", "0"), false},
		{"a Range one past its top", tally("0", "0", dayPast, "0"), false},
		{"a Range one below its bottom", tally("0", "0", "-"+dayPast, "0"), false},
		{"a collection element one past its kind", tally("0", "0", "0", u64Past), false},
		{"a leading zero", tally("0", "042", "0", "0"), false},
	}
	r := wideRegistry(t)
	doc := mustGen(t, r.openapiFile)
	api := startAPI(t, wide.Table(), wideBindings(wide.Counter{}), []byte(doc))
	bodies := make([]string, len(cases))
	for i, c := range cases {
		bodies[i] = c.body
	}
	decoded := decodeVerdicts(t, r, "decodeTally", bodies)
	var main strings.Builder
	main.WriteString("import { talliesPutEndpoint, counterGetEndpoint } from \"./client.gen.ts\";\n")
	for _, c := range cases {
		main.WriteString("console.log(talliesPutEndpoint.request({ body: " + c.body + " }) === undefined ? \"refused\" : \"sent\");\n")
	}
	urls := []struct {
		id, after string
		ok        bool
	}{{u64Max, "0", true}, {"", "0", false}}
	for _, u := range urls {
		main.WriteString("console.log(counterGetEndpoint.request({ id: \"" + u.id + "\", after: \"" + u.after + "\" }) === undefined ? \"refused\" : \"sent\");\n")
	}
	sent := runClient(t, r, main.String())
	if len(sent) != len(cases)+len(urls) {
		t.Fatalf("node printed %d lines, want %d:\n%s", len(sent), len(cases)+len(urls), strings.Join(sent, "\n"))
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := send(t, api, http.MethodPost, "/api/tallies/put", c.body)
			if got := w.Code == http.StatusOK; got != c.ok {
				t.Errorf("the binder answered %d %s, want ok %v", w.Code, w.Body, c.ok)
			}
			if got := decoded[i] == "ok"; got != c.ok {
				t.Errorf("decodeTally = %q, want ok %v", decoded[i], c.ok)
			}
			if want := map[bool]string{true: "sent", false: "refused"}[c.ok]; sent[i] != want {
				t.Errorf("talliesPutEndpoint.request = %s, want %s", sent[i], want)
			}
		})
	}
	for i, u := range urls {
		t.Run("counter.get "+u.id+" after "+u.after, func(t *testing.T) {
			if want := map[bool]string{true: "sent", false: "refused"}[u.ok]; sent[len(cases)+i] != want {
				t.Errorf("counterGetEndpoint.request = %s, want %s", sent[len(cases)+i], want)
			}
		})
	}
	t.Run("arbitraries draw within each kind", func(t *testing.T) {
		arbs := mustGen(t, r.arbitrariesFile)
		for _, want := range []string{
			`fc.bigInt({ min: globalThis.BigInt("0"), max: globalThis.BigInt("` + u64Max + `") }).map(globalThis.String)`,
			`fc.bigInt({ min: globalThis.BigInt("` + i64Min + `"), max: globalThis.BigInt("9223372036854775807") }).map(globalThis.String)`,
			`fc.bigInt({ min: globalThis.BigInt("-` + dayMax + `"), max: globalThis.BigInt("` + dayMax + `") }).map(globalThis.String)`,
		} {
			if !strings.Contains(arbs, want) {
				t.Errorf("arbitraries.gen.ts has no %s", want)
			}
		}
	})
}

// TestIntegerKeys: encoding/json writes an integer map key as its decimal
// text and reads back only one in its kind's range, and httpwire refuses two
// keys naming the same integer, so the decoder and request() refuse each
// key the binder does.
func TestIntegerKeys(t *testing.T) {
	tally := func(members string) string {
		return `{"values":{},"list":[],"big":"0","ubig":"0","day":"0",` + members + `}`
	}
	cases := []struct {
		name, decoder, row, path, body string
		ok                             bool
	}{
		{"uint64 keys at each extreme", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"keys":{"0":"a","18446744073709551615":"b"}`), true},
		{"a uint64 key one past its kind", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"keys":{"18446744073709551616":"a"}`), false},
		{"a key that is no integer", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"keys":{"abc":"a"}`), false},
		{"a negative unsigned key", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"keys":{"-1":"a"}`), false},
		{"a key with a leading zero", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"keys":{"042":"a"}`), false},
		{"int8 keys at each extreme", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"signed":{"-128":true,"127":false}`), true},
		{"an int8 key one past its kind", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"signed":{"128":true}`), false},
		{"two keys naming one integer", "decodeTally", "talliesPutEndpoint", "/api/tallies/put", tally(`"signed":{"0":true,"-0":false}`), false},
		{"a named map's top key", "decodeSlots", "slotsPutEndpoint", "/api/slots/put", `{"65535":"a"}`, true},
		{"a named map's key one past its kind", "decodeSlots", "slotsPutEndpoint", "/api/slots/put", `{"65536":"a"}`, false},
	}
	r := wideRegistry(t)
	doc := mustGen(t, r.openapiFile)
	api := startAPI(t, wide.Table(), wideBindings(wide.Counter{}), []byte(doc))
	var main strings.Builder
	main.WriteString("import { talliesPutEndpoint, slotsPutEndpoint } from \"./client.gen.ts\";\n")
	for _, c := range cases {
		main.WriteString("console.log(" + c.row + ".request({ body: " + c.body + " }) === undefined ? \"refused\" : \"sent\");\n")
	}
	sent := runClient(t, r, main.String())
	if len(sent) != len(cases) {
		t.Fatalf("node printed %d lines, want %d:\n%s", len(sent), len(cases), strings.Join(sent, "\n"))
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := send(t, api, http.MethodPost, c.path, c.body)
			if got := w.Code == http.StatusOK; got != c.ok {
				t.Errorf("the binder answered %d %s, want ok %v", w.Code, w.Body, c.ok)
			}
			if got := decodeVerdicts(t, r, c.decoder, []string{c.body})[0]; (got == "ok") != c.ok {
				t.Errorf("%s = %q, want ok %v", c.decoder, got, c.ok)
			}
			if want := map[bool]string{true: "sent", false: "refused"}[c.ok]; sent[i] != want {
				t.Errorf("%s.request = %s, want %s", c.row, sent[i], want)
			}
		})
	}
	t.Run("arbitraries draw keys within each kind", func(t *testing.T) {
		arbs := mustGen(t, r.arbitrariesFile)
		for _, want := range []string{
			`fc.dictionary(fc.bigInt({ min: globalThis.BigInt("0"), max: globalThis.BigInt("18446744073709551615") }).map(globalThis.String)`,
			`fc.dictionary(fc.bigInt({ min: globalThis.BigInt("-128"), max: globalThis.BigInt("127") }).map(globalThis.String)`,
		} {
			if !strings.Contains(arbs, want) {
				t.Errorf("arbitraries.gen.ts has no %s", want)
			}
		}
	})
}

// TestCheckKeysLooserPattern: the generated decoders pass checkKeys only
// the canonical decimal patterns, so its refusal of two keys naming one
// integer is for a hand-written decoder with a looser pattern, which the
// Validators module of docs/generated-files.md lets build on the helpers.
func TestCheckKeysLooserPattern(t *testing.T) {
	main := `import { checkKeys } from "./validators.gen.ts";
for (const body of ['{"0":"a","-0":"b"}', '{"0":"a","1":"b"}']) {
  try {
    checkKeys(JSON.parse(body), "^-?[0-9]+$", "-128", "127");
    console.log("ok");
  } catch (e) {
    console.log(e instanceof Error ? e.message : String(e));
  }
}
`
	got := runClient(t, wideRegistry(t), main)
	if want := []string{"$[*]: names the same integer key as another member", "ok"}; !slices.Equal(got, want) {
		t.Errorf("checkKeys under ^-?[0-9]+$ printed %q, want %q", got, want)
	}
}
