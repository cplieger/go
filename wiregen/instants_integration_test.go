//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/instants"
)

// instantArg is the instant every argument but the one under test takes, a
// text no case of instantCases repeats.
const instantArg = "2000-01-01T00:00:00Z"

// instantCases are the texts the client and the binder judge at each
// place, in order: chosen edges of the grammar, ok for those it admits and
// refused for the others.
var instantCases = []struct {
	text string
	ok   bool
}{
	{"2026-12-23T11:34:56Z", true},
	{"2026-12-23T11:34:56.123456789Z", true},      // nine fraction digits
	{"2026-12-23T11:34:56.5+01:00", true},         // a + survives the path and the query
	{"0001-01-01T00:00:00Z", true},                // the zero time
	{"9999-12-31T23:59:59.999999999-23:59", true}, // MaxInstantBytes long
	{"2026-12-23T11:34:56+23:59", true},           // the top offset
	{"2026-12-23T11:34:56+00:00", true},           // Go's writer gives Z
	{"2026-12-23T11:34:56.500Z", true},            // Go's writer gives .5
	{"2026-12-23T11:34:56.1234567890Z", false},    // ten fraction digits
	{"9999-12-31T23:59:59.999999999-23:590", false},
	{"2026-12-23 11:34:56Z", false},
	{"2026-12-23t11:34:56z", false},
	{"2026-12-23T11:34:56", false},       // no offset
	{"2026-02-30T11:34:56Z", false},      // no such day
	{"2026-12-23T24:00:00Z", false},      // no such hour
	{"2026-12-23T11:34:56+24:00", false}, // no such offset hour
	{"2026-12-23T11:34:56+01:60", false}, // no such offset minute
	{"2026-12-23T1:34:56Z", false},       // Go's reader takes a one-digit hour
	{"2026-12-23T11:34:56,5Z", false},    // and a comma before the fraction
}

// instantPlaces are the places a request carries a time.Time at, as
// instantPlacesMain names them.
var instantPlaces = []string{"body", "key", "item", "value", "ptr", "maybe", "inner", "case", "path", "query", "list", "weeks", "header"}

const instantPlacesMain = `import { eventGetEndpoint, eventsPutEndpoint, eventsSpreadEndpoint } from "./client.gen.js";
import type { SpreadInput } from "./types.gen.js";

type Spec = { readonly method: string; readonly path: string; readonly headers?: Readonly<Record<string, string>>; readonly body?: { readonly value?: unknown } };
const show = (place: string, text: string, spec: Spec | undefined): void => {
  const body = spec?.body === undefined ? undefined : JSON.stringify(spec.body.value);
  console.log(JSON.stringify({ place, text, sent: spec !== undefined, method: spec?.method, path: spec?.path, headers: spec?.headers, body }));
};
const ok = ARG;
const get = (o: { at?: string; days?: readonly string[]; after?: string; weeks?: readonly string[]; eventSince?: string }): Spec | undefined =>
  eventGetEndpoint.request({ at: ok, days: [ok], after: ok, eventSince: ok, ...o });
const spread = (o: Partial<SpreadInput>): Spec | undefined =>
  eventsSpreadEndpoint.request({ body: { by_name: { a: ok }, ptr: ok, maybe: ok, inner: { at: ok }, items: [ok], mark: { kind: "at", at: ok }, ...o } });
for (const text of TEXTS) {
  show("body", text, eventsPutEndpoint.request({ body: { at: text, marks: {} } }));
  show("key", text, eventsPutEndpoint.request({ body: { at: ok, marks: { [text]: "x" } } }));
  show("item", text, spread({ items: [ok, text] }));
  show("value", text, spread({ by_name: { a: ok, b: text } }));
  show("ptr", text, spread({ ptr: text }));
  show("maybe", text, spread({ maybe: text }));
  show("inner", text, spread({ inner: { at: text } }));
  show("case", text, spread({ mark: { kind: "at", at: text } }));
  show("path", text, get({ at: text }));
  show("query", text, get({ after: text }));
  show("list", text, get({ days: [ok, text] }));
  show("weeks", text, get({ weeks: [text] }));
  show("header", text, get({ eventSince: text }));
}
`

// instantSpec is one line instantPlacesMain prints: the text tried at a
// place and the request the client built for it, if any.
type instantSpec struct {
	Headers map[string]string `json:"headers"`
	Place   string            `json:"place"`
	Text    string            `json:"text"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Body    string            `json:"body"`
	Sent    bool              `json:"sent"`
}

// instantBindings answer each row's instants back: events.put and
// events.spread their body, event.get the path's instant as at and the
// query's, each list's and the header's as the keys of marks.
func instantBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("events.put", func(_ context.Context, c httpwire.Call[none, none, instants.Event, none]) (instants.Event, error) {
			return c.Body, nil
		}),
		httpwire.Bind("events.spread", func(_ context.Context, c httpwire.Call[none, none, instants.Spread, none]) (instants.Spread, error) {
			return c.Body, nil
		}),
		httpwire.Bind("event.get", func(_ context.Context, c httpwire.Call[instants.EventKey, instants.Window, none, instants.Since]) (instants.Event, error) {
			marks := map[time.Time]string{c.Query.After: "after", c.Headers.At: "since"}
			for _, d := range c.Query.Days {
				marks[d] = "day"
			}
			for _, d := range c.Query.Weeks {
				marks[d] = "week"
			}
			return instants.Event{At: c.Params.At, Marks: marks}, nil
		}),
	}
}

// TestInstantPlaces runs the generated client under node with each of
// instantCases at each of instantPlaces. request() builds a request for a
// text the grammar admits, carrying the text exactly as given, and the
// binder takes that request as sent and answers the same instant back; for
// any other text request() answers undefined, sending nothing, and the
// binder refuses the same text at the same place.
func TestInstantPlaces(t *testing.T) {
	texts := make([]string, 0, len(instantCases))
	admitted := map[string]bool{}
	for _, c := range instantCases {
		texts = append(texts, c.text)
		admitted[c.text] = c.ok
	}
	encoded, err := json.Marshal(texts)
	if err != nil {
		t.Fatal(err)
	}
	main := strings.NewReplacer("ARG", `"`+instantArg+`"`, "TEXTS", string(encoded)).Replace(instantPlacesMain)
	r := instantsRegistry(t)
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main})
	api := startAPI(t, instants.Table(), instantBindings(), []byte(mustGen(t, r.openapiFile)))
	seen := map[[2]string]bool{}
	for line := range strings.Lines(out) {
		var s instantSpec
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatalf("node printed %q: %v", line, err)
		}
		if _, ok := admitted[s.Text]; !ok || !slices.Contains(instantPlaces, s.Place) {
			t.Errorf("node printed %s %s, which is no case", s.Place, s.Text)
			continue
		}
		if seen[[2]string{s.Place, s.Text}] {
			t.Errorf("node printed %s %s twice", s.Place, s.Text)
		}
		seen[[2]string{s.Place, s.Text}] = true
		t.Run(s.Place+" "+s.Text, func(t *testing.T) {
			if s.Sent != admitted[s.Text] {
				t.Fatalf("request() sent %v, want %v", s.Sent, admitted[s.Text])
			}
			if s.Sent {
				if got := sentInstant(t, s); got != s.Text {
					t.Errorf("the client sent %q, want the text as given", got)
				}
				checkInstantEcho(t, api, s)
				return
			}
			req, want, field := refusedInstantRequest(t, s.Place, s.Text)
			w := httptest.NewRecorder()
			api.ServeHTTP(w, req)
			code, fields := envelopeOf(t, w)
			if code != want {
				t.Errorf("the binder answered %d %s to the text request() refused, want %s", w.Code, w.Body, want)
			}
			if field == "" {
				return
			}
			if len(fields) != 1 || fields[0].Path != field || fields[0].Code != instantFieldCode(s.Text) {
				t.Errorf("the binder refused fields %+v, want one at %s with code %s", fields, field, instantFieldCode(s.Text))
			}
		})
	}
	for _, c := range instantCases {
		for _, place := range instantPlaces {
			if !seen[[2]string{place, c.text}] {
				t.Errorf("node printed no line for %s %s", place, c.text)
			}
		}
	}
}

// sentInstant answers the text the request s's client built carries at
// s's place.
func sentInstant(t *testing.T, s instantSpec) string {
	t.Helper()
	path, rawQuery, _ := strings.Cut(s.Path, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatal(err)
	}
	switch s.Place {
	case "path":
		seg, err := url.PathUnescape(strings.TrimPrefix(path, "/api/events/"))
		if err != nil {
			t.Fatal(err)
		}
		return seg
	case "query":
		return query.Get("after")
	case "list":
		if days := query["days"]; len(days) == 2 {
			return days[1]
		}
		t.Fatalf("the client sent days %v, want two", query["days"])
	case "weeks":
		if weeks := query["weeks"]; len(weeks) == 1 {
			return weeks[0]
		}
		t.Fatalf("the client sent weeks %v, want one", query["weeks"])
	case "header":
		return s.Headers["Event-Since"]
	}
	return bodyInstant(t, []byte(s.Body), s.Place, func(m map[string]string) string {
		for k := range m {
			return k
		}
		return ""
	})
}

// bodyInstant answers the instant a body or an answer carries at place,
// reading a map key with key.
func bodyInstant(t *testing.T, b []byte, place string, key func(map[string]string) string) string {
	t.Helper()
	var v struct {
		ByName map[string]string `json:"by_name"`
		Marks  map[string]string `json:"marks"`
		Ptr    *string           `json:"ptr"`
		Maybe  *string           `json:"maybe"`
		Inner  struct {
			At string `json:"at"`
		} `json:"inner"`
		Mark struct {
			At string `json:"at"`
		} `json:"mark"`
		At    string   `json:"at"`
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	deref := func(p *string) string {
		if p == nil {
			t.Fatalf("%s carries no %s", b, place)
		}
		return *p
	}
	switch place {
	case "body":
		return v.At
	case "key":
		return key(v.Marks)
	case "item":
		if len(v.Items) != 2 {
			t.Fatalf("%s carries items %v, want two", b, v.Items)
		}
		return v.Items[1]
	case "value":
		return v.ByName["b"]
	case "ptr":
		return deref(v.Ptr)
	case "maybe":
		return deref(v.Maybe)
	case "inner":
		return v.Inner.At
	case "case":
		return v.Mark.At
	}
	t.Fatalf("no place %q", place)
	return ""
}

// checkInstantEcho sends s's request as the client built it, by its own
// method, and requires the binder to answer 200 with the same instant at
// its place: Go's writer may spell it otherwise, so the instants compare.
func checkInstantEcho(t *testing.T, api http.Handler, s instantSpec) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), s.Method, s.Path, strings.NewReader(s.Body))
	if s.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range s.Headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("the binder answered %d %s to the request the client built", w.Code, w.Body)
	}
	want := instantOf(t, s.Text)
	place := s.Place
	switch place {
	case "path":
		place = "body"
	case "query", "list", "weeks", "header":
		place = "key"
	}
	mark := map[string]string{"key": "x", "query": "after", "list": "day", "weeks": "week", "header": "since"}[s.Place]
	got := bodyInstant(t, w.Body.Bytes(), place, func(m map[string]string) string {
		for k, v := range m {
			if instantOf(t, k).Equal(want) && v == mark {
				return k
			}
		}
		t.Fatalf("the answer's marks %v hold no %q under %s", m, mark, s.Text)
		return ""
	})
	if s.Place == "case" && want.IsZero() {
		// Mark's at is omitzero, so the answer leaves the zero time out.
		if got != "" {
			t.Errorf("the answer carries %q at case, want the zero time left out", got)
		}
		return
	}
	if !instantOf(t, got).Equal(want) {
		t.Errorf("the answer carries %q at %s, want %s", got, s.Place, s.Text)
	}
}

// instantOf parses text, an instant the binder took or wrote.
func instantOf(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	return at
}

// instantPattern is httpwire's instant grammar.
var instantPattern = regexp.MustCompile(httpwire.PatternInstant)

// instantFieldCode is the field code the binder refuses text with: range
// past MaxInstantBytes, pattern for another spelling, else malformed.
func instantFieldCode(text string) string {
	switch {
	case len(text) > httpwire.MaxInstantBytes:
		return "range"
	case !instantPattern.MatchString(text):
		return "pattern"
	}
	return "malformed"
}

// refusedInstantRequest is the request that carries text at place, every
// other instant being instantArg, the code the binder refuses it with, and
// the refused field's path, "" where the code carries none.
func refusedInstantRequest(t *testing.T, place, text string) (req *http.Request, code, field string) {
	t.Helper()
	post := func(path string, body map[string]any) *http.Request {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	spread := map[string]any{
		"by_name": map[string]string{"a": instantArg}, "ptr": instantArg, "maybe": instantArg,
		"inner": map[string]string{"at": instantArg}, "items": []string{instantArg}, "mark": map[string]string{"kind": "at", "at": instantArg},
	}
	switch place {
	case "body":
		return post("/api/events/put", map[string]any{"at": text, "marks": map[string]string{}}), "invalid_body", "at"
	case "key":
		return post("/api/events/put", map[string]any{"at": instantArg, "marks": map[string]string{text: "x"}}), "invalid_body", "marks[" + text + "]"
	}
	members := map[string]struct {
		value      any
		name, path string
	}{
		"item":  {[]string{instantArg, text}, "items", "items[1]"},
		"value": {map[string]string{"a": instantArg, "b": text}, "by_name", "by_name[b]"},
		"ptr":   {text, "ptr", "ptr"},
		"maybe": {text, "maybe", "maybe"},
		"inner": {map[string]string{"at": text}, "inner", "inner.at"},
		"case":  {map[string]string{"kind": "at", "at": text}, "mark", "mark.at"},
	}
	if m, ok := members[place]; ok {
		spread[m.name] = m.value
		return post("/api/events/spread", spread), "invalid_body", m.path
	}
	at, query, since, want := instantArg, url.Values{"days": {instantArg}, "after": {instantArg}}, instantArg, "bad_query"
	switch place {
	case "path":
		at, want = text, "invalid_path"
	case "query":
		query.Set("after", text)
		field = "after"
	case "list":
		query.Add("days", text)
		field = "days[1]"
	case "weeks":
		query.Set("weeks", text)
		field = "weeks[0]"
	case "header":
		since, want = text, "bad_header"
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/events/"+url.PathEscape(at)+"?"+query.Encode(), http.NoBody)
	req.Header.Set("Event-Since", since)
	return req, want, field
}

// envelopeField is one field of an error envelope.
type envelopeField struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

// envelopeOf answers the code and the fields of w's error envelope, failing
// the test when w is not one.
func envelopeOf(t *testing.T, w *httptest.ResponseRecorder) (string, []envelopeField) {
	t.Helper()
	var e struct {
		Code   string          `json:"code"`
		Fields []envelopeField `json:"fields"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Code == "" {
		t.Fatalf("the binder answered %d %s, not an error envelope", w.Code, w.Body)
	}
	return e.Code, e.Fields
}

// TestInstantAnswers runs the generated decoders under node: an answer Go
// wrote keeps each instant's text whole, all nine fraction digits included,
// at every place, and one a Go server never writes, with ten digits, is
// refused at its path.
func TestInstantAnswers(t *testing.T) {
	at := time.Date(2026, 12, 23, 11, 34, 56, 123456789, time.FixedZone("", 3600))
	text := at.Format(time.RFC3339Nano)
	event, err := json.Marshal(instants.Event{At: at, Marks: map[time.Time]string{at: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	spread, err := json.Marshal(instants.Spread{
		ByName: map[string]time.Time{"b": at}, Ptr: &at, Maybe: httpwire.Null[time.Time]{V: at, Valid: true},
		Inner: instants.Inner{At: at}, Items: []time.Time{at, at}, Mark: instants.Mark{Kind: "at", At: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	const ten = "2026-12-23T11:34:56.1234567890+01:00"
	bad := func(member, value string) string {
		return strings.Replace(string(spread), `"`+member+`":`+value, `"`+member+`":`+strings.ReplaceAll(value, text, ten), 1)
	}
	q := `"` + text + `"`
	cases := []struct {
		decoder, body, want string
	}{
		{"decodeEvent", string(event), ""},
		{"decodeEvent", `{"at":"` + ten + `","marks":{}}`, "$.event.at: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeEvent", `{"at":` + q + `,"marks":{"` + ten + `":"x"}}`, "$.event.marks[*]: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", string(spread), ""},
		{"decodeSpread", bad("items", "["+q+","+q+"]"), "$.spread.items[0]: $.spread.items: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", bad("by_name", `{"b":`+q+`}`), "$.spread.by_name[*]: $.spread.by_name: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", bad("ptr", q), "$.spread.ptr: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", bad("maybe", q), "$.spread.maybe: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", bad("inner", `{"at":`+q+`}`), "$.inner.at: expected an RFC 3339 date-time as a Go server writes it"},
		{"decodeSpread", bad("mark", `{"at":`+q+`,"kind":"at"}`), "$.mark.at: expected an RFC 3339 date-time as a Go server writes it"},
	}
	var main strings.Builder
	main.WriteString("import { decodeEvent, decodeSpread } from \"./decoders.gen.js\";\n")
	main.WriteString("const run = (decode: (v: unknown) => unknown, body: string): void => {\n")
	main.WriteString("  try {\n    console.log(JSON.stringify({ value: decode(JSON.parse(body)) }));\n  } catch (e) {\n    console.log(JSON.stringify({ error: (e as Error).message }));\n  }\n};\n")
	for _, c := range cases {
		b, err := json.Marshal(c.body)
		if err != nil {
			t.Fatal(err)
		}
		main.WriteString("run(" + c.decoder + ", " + string(b) + ");\n")
	}
	out := runHTTPWireTS(t, instantsRegistry(t), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main.String()})
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(cases) {
		t.Fatalf("node printed %d lines for %d bodies:\n%s", len(lines), len(cases), out)
	}
	for i, c := range cases {
		var got struct {
			Value json.RawMessage `json:"value"`
			Error string          `json:"error"`
		}
		if err := json.Unmarshal([]byte(lines[i]), &got); err != nil {
			t.Fatalf("node printed %q: %v", lines[i], err)
		}
		if got.Error != c.want {
			t.Errorf("%s(%s) threw %q, want %q", c.decoder, c.body, got.Error, c.want)
		}
		if c.want != "" {
			continue
		}
		places := []string{"body", "key"}
		if c.decoder == "decodeSpread" {
			places = []string{"item", "value", "ptr", "maybe", "inner", "case"}
		}
		for _, place := range places {
			if v := bodyInstant(t, got.Value, place, func(m map[string]string) string {
				for k := range m {
					return k
				}
				return ""
			}); v != text {
				t.Errorf("%s kept %q at %s, want %q", c.decoder, v, place, text)
			}
		}
	}
}

// TestInstantUntypedCallers runs request() under node with arguments a
// caller outside TypeScript's checks passes. A query list, required (days)
// or optional (weeks), is checked and sent as one copy: a getter item's
// first answer is sent, and a list's iterator is judged by what it yields.
// A hole, null, a throwing item getter and an array-like are refused for
// either list, and undefined for a required list, query value, path or
// header, each answering undefined, never a throw. An empty optional list
// sends nothing.
func TestInstantUntypedCallers(t *testing.T) {
	main := `import { eventGetEndpoint } from "./client.gen.js";
const ok = "` + instantArg + `";
const run = (name: string, build: () => unknown): void => {
  try {
    const spec = build() as { readonly path: string } | undefined;
    console.log(name + " " + (spec === undefined ? "undefined" : spec.path));
  } catch {
    console.log(name + " threw");
  }
};
const hole = [ok] as string[];
hole.length = 2;
const flip = [ok, ok];
let reads = 0;
globalThis.Object.defineProperty(flip, 1, { get: () => (reads++ === 0 ? ok : "2026-12-23T11:34:56.1234567890Z") });
const throws = [ok];
globalThis.Object.defineProperty(throws, 0, { get: () => { throw new globalThis.Error("item"); } });
const yields = [] as string[];
globalThis.Object.defineProperty(yields, globalThis.Symbol.iterator, { value: function* () { yield "2026-12-23T11:34:56.1234567890Z"; } });
const arrayLike = { length: 1, 0: ok } as unknown as string[];
const args = { at: ok, days: [ok], after: ok, eventSince: ok };
run("hole", () => eventGetEndpoint.request({ ...args, days: hole }));
run("getter", () => eventGetEndpoint.request({ ...args, days: flip }));
run("path", () => eventGetEndpoint.request({ ...args, at: undefined as unknown as string }));
run("header", () => eventGetEndpoint.request({ ...args, eventSince: undefined as unknown as string }));
run("after undefined", () => eventGetEndpoint.request({ ...args, after: undefined as unknown as string }));
run("days undefined", () => eventGetEndpoint.request({ ...args, days: undefined as unknown as string[] }));
reads = 0;
run("weeks getter", () => eventGetEndpoint.request({ ...args, weeks: flip }));
for (const [name, list] of [["hole", hole], ["null", null as unknown as string[]], ["throws", throws], ["array-like", arrayLike], ["iterator", yields], ["empty", [] as string[]]] as const) {
  run("days " + name, () => eventGetEndpoint.request({ ...args, days: list }));
  run("weeks " + name, () => eventGetEndpoint.request({ ...args, weeks: list }));
}
`
	out := runHTTPWireTS(t, instantsRegistry(t), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main})
	enc := strings.ReplaceAll(instantArg, ":", "%3A") // encodeURIComponent's and URLSearchParams' form
	base := "/api/events/" + enc + "?days=" + enc + "&after=" + enc
	want := strings.Join([]string{
		"hole undefined",
		"getter /api/events/" + enc + "?days=" + enc + "&days=" + enc + "&after=" + enc,
		"path undefined",
		"header undefined",
		"after undefined undefined",
		"days undefined undefined",
		"weeks getter " + base + "&weeks=" + enc + "&weeks=" + enc,
		"days hole undefined", "weeks hole undefined",
		"days null undefined", "weeks null undefined",
		"days throws undefined", "weeks throws undefined",
		"days array-like undefined", "weeks array-like undefined",
		"days iterator undefined", "weeks iterator undefined",
		"days empty undefined", "weeks empty " + base,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

// TestInstantHeaderOnlyRequest runs request() under node for a row whose
// only instant is a header: a text Go writes is sent as given, and one it
// never writes answers undefined.
func TestInstantHeaderOnlyRequest(t *testing.T) {
	d, err := httpwire.Derive(instants.HeaderTable(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	main := `import { noteGetEndpoint } from "./client.gen.js";
for (const since of ["` + instantArg + `", "2026-12-23T11:34:56.1234567890Z"]) {
  const spec = noteGetEndpoint.request({ eventSince: since });
  console.log(spec === undefined ? "undefined" : spec.headers?.["Event-Since"]);
}
`
	out := runHTTPWireTS(t, tableRegistry(t, d), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main})
	if want := instantArg + "\nundefined\n"; out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}
