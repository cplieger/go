//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/sends"
)

// sendsMain tries each value at each place of a request that is right but
// for it, and prints whether the client built the request and what goes out:
// the client's own request, or for a refused value the one that a client
// checking nothing sends, the text of each value where its name says.
const sendsMain = `import { sendsGet, sendsGetEndpoint, sendsPut, sendsPutEndpoint } from "./client.gen.js";
import { useFetch } from "./fetch-client.js";

const max = Number.MAX_SAFE_INTEGER;
const inLevel = [-4, -3, -0, 7, 8, 1.5, NaN, Infinity, "1", "x", false, null];
const inName = ["", "a", "ab", "abcde", "abcdef", "éa", "ééa", "ééé", false, null];
const inColor = ["red", "blue", "Red", "", "green", "constructor", false, null];
const inFlag = [true, false, "true", "1", 1, 0, "", null];
const inWhole = [-max - 1, -max, 0, max, max + 1, 0.5, 1e21, NaN, "x", false];
const edges: Record<string, readonly unknown[]> = {
  "path.name": inName, "path.level": inLevel, "path.color": inColor, "path.flag": inFlag,
  "query.whole": [...inWhole, undefined], "query.word": [...inName, undefined], "query.tiny": [-129, -128, 127, 128, undefined],
  "query.count": [-1, 0, max, max + 1], "query.on": inFlag, "query.tint": inColor, "query.form": ["round", "square", "", 1],
  "query.text": ["-4", "-3", "0", "-0", "7", "8", "07", "+1", "1.0", "", 1, null], "query.truth": ["true", "false", "True", "1", "", true],
  "query.names": [[], ["ab"], ["ab", "abcde"], ["ab", "ab", "ab"], ["ab", "a"], ["abcdef"], ["ab", 1], ["ab", false], ["ab", undefined], undefined],
  "query.levels": [[], [1], [1, 7], [1, 8], [-4, 1], [1, 2, 3, 4], [1, 1.5], [1, NaN], [1, "x"], [1, "2"]],
  "query.colors": [["red"], ["red", "blue"], ["red", "green"], ["red", "blue", "red"], ["red", null]],
  "query.flags": [[true], [true, false], [true, "false"], [true, 1]],
  "headers.sendsName": [...inName.filter((v) => v !== "" && (typeof v !== "string" || !v.includes("é"))), undefined], "headers.sendsLevel": [...inLevel, undefined],
  "headers.sendsColor": inColor, "headers.sendsFlag": inFlag,
  "body.whole": inWhole, "body.level": [-4, -3, 7, 8, 1.5, "1", false], "body.tiny": [-1, 0, 255, 256], "body.maybe": [max, max + 1, 0.5, undefined],
  "body.list": [[], [-32768, 32767], [0, 32768], [0, 0.5]], "body.map": [{}, { a: max }, { a: 1, b: max + 1 }], "body.inner": [{ n: 4294967295 }, { n: 4294967296 }],
  "body.choice": [{ kind: "some", n: 7 }, { kind: "some", n: 8 }, { kind: "some" }],
};
const header = (name: string): string => name.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());
const good = (): Record<string, Record<string, unknown>> => ({
  path: { name: "ab", level: 1, color: "red", flag: true }, query: { whole: 1 }, headers: {},
  body: { whole: 1, level: 1, tiny: 1, list: [], map: {}, inner: { n: 1 }, choice: { kind: "some", n: 1 } },
});
let fetched = 0;
useFetch(async () => {
  fetched++;
  return new Response(null, { status: 204, headers: { "Wire-Version": "1.0" } });
});
for (const [at, values] of Object.entries(edges)) {
  const [place, name] = at.split(".") as [string, string];
  for (const value of values) {
    const parts = good();
    parts[place]![name] = value;
    const args = (place === "body" ? { body: parts["body"] } : { ...parts["path"], ...parts["query"], ...parts["headers"] }) as never;
    const spec = (place === "body" ? sendsPutEndpoint : sendsGetEndpoint).request(args) as
      | { readonly path: string; readonly headers?: Record<string, string>; readonly body?: { readonly value: unknown } } | undefined;
    const query = new URLSearchParams();
    for (const [k, v] of Object.entries(parts["query"]!)) {
      for (const one of Array.isArray(v) ? v : v === undefined ? [] : [v]) {
        query.append(k, String(one));
      }
    }
    const raw = {
      path: place === "body" ? "/api/sends/put" : "/api/sends/" + Object.values(parts["path"]!).map((v) => encodeURIComponent(String(v))).join("/") + "?" + query.toString(),
      headers: Object.fromEntries(Object.entries(parts["headers"]!).filter(([, v]) => v !== undefined).map(([k, v]) => [header(k), String(v)])),
    };
    const before = fetched;
    const answer = await (place === "body" ? sendsPut(args) : sendsGet(args));
    console.log(JSON.stringify({
      at, value: value === undefined ? "undefined" : typeof value === "number" ? String(value) : JSON.stringify(value), typed: typeof value,
      sent: spec !== undefined, fetched: fetched - before, answer: answer.ok ? "" : answer.failure,
      path: spec?.path ?? raw.path, headers: spec === undefined ? raw.headers : (spec.headers ?? {}),
      body: place === "body" ? JSON.stringify(spec?.body?.value ?? parts["body"]) : "",
    }));
  }
}
`

// typeOnly are the values the client refuses for their type alone: the text
// they are sent as is one the binder takes, and it cannot see the type.
var typeOnly = []string{
	`path.level "1"`, `path.flag "true"`, `query.on "true"`, `query.text 1`, `query.truth true`,
	`query.levels [1,"2"]`, `query.flags [true,"false"]`, `path.name false`, `path.name null`, `query.word false`, `query.word null`,
	`query.names ["ab",false]`, `headers.sendsLevel "1"`, `headers.sendsName false`, `headers.sendsName null`, `headers.sendsFlag "true"`,
}

// TestTheClientSendsWhatTheBinderTakes: at each edge of each limit the
// document states of a path, query or header value, a list's item and a
// number of a JSON body, the client and httpwire's reader give one answer.
// The binder takes every request the client builds and refuses what the
// client refused, sent as a client that checks nothing would. A refused
// call answers invalid and sends nothing.
func TestTheClientSendsWhatTheBinderTakes(t *testing.T) {
	d, err := httpwire.Derive(sends.Table(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	r := tableRegistry(t, d)
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[sends.Color](), wiregen.StringEnum[sends.Shape]()}
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[sends.Choice](), Tag: "kind", Cases: map[string][]string{"some": {"n"}}}}
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": sendsMain})
	api := startAPI(t, sends.Table(), []httpwire.Binding{
		httpwire.Bind("sends.get", func(context.Context, httpwire.Call[sends.Path, sends.Query, none, sends.Headers]) (none, error) {
			return none{}, nil
		}),
		httpwire.Bind("sends.put", func(context.Context, httpwire.Call[none, none, sends.Body, none]) (none, error) { return none{}, nil }),
	}, []byte(mustGen(t, r.openapiFile)))
	verdicts := map[string]map[bool]bool{}
	for line := range strings.Lines(out) {
		var s struct {
			Headers                              map[string]string
			At, Value, Typed, Answer, Path, Body string
			Fetched                              int
			Sent                                 bool
		}
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatalf("node printed %q: %v", line, err)
		}
		name := s.At + " " + s.Value
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, s.Path, http.NoBody)
		if s.Body != "" {
			req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.Path, strings.NewReader(s.Body))
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range s.Headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		takes := w.Code == http.StatusNoContent
		if takes != (s.Sent || slices.Contains(typeOnly, name)) {
			t.Errorf("%s: the client sends it: %v, the binder answers %d %s", name, s.Sent, w.Code, w.Body)
		}
		if s.Sent && slices.Contains(typeOnly, name) {
			t.Errorf("%s: the client sends a value of another type", name)
		}
		if want := map[bool]string{false: "invalid"}[s.Sent]; s.Answer != want || (s.Fetched == 1) != s.Sent {
			t.Errorf("%s: the call answered %q after %d requests, want %q", name, s.Answer, s.Fetched, want)
		}
		if verdicts[s.At] == nil {
			verdicts[s.At] = map[bool]bool{}
		}
		verdicts[s.At][s.Sent] = true
	}
	if len(verdicts) != 29 {
		t.Errorf("node tried %d places, want 29", len(verdicts))
	}
	for at, v := range verdicts {
		if len(v) != 2 {
			t.Errorf("%s: every value has one verdict, %v", at, v)
		}
	}
}
