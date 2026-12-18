//go:build integration

package wiregen_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/hosttable"
	"github.com/cplieger/go/wiregen/v3/testdata/transport"
)

// The expected values here come from @cplieger/httpwire: its formatters'
// and fake server's types, and TRANSPORT_FIXTURE's rows and cases.

func fetchTS(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/client/fetch-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// transportRegistry is the client of TRANSPORT_FIXTURE's rows over the
// fetch transport.
func transportRegistry(t *testing.T) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(transport.Table(), transport.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	r := tableRegistry(t, d)
	return r
}

func TestClientTypeChecksAgainstHTTPWire(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.save")))
	dir := httpwireProject(t, r, map[string]string{"api-client.ts": transportTS(t)})
	client, err := os.ReadFile(dir + "/client.gen.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(client), `from "@cplieger/httpwire"`) {
		t.Fatalf("the fixture table's client imports no formatter from @cplieger/httpwire")
	}
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Errorf("tsc refused the client against @cplieger/httpwire: %v\n%s", err, out)
	}
}

const fakeServerMain = `import { createFakeServer } from "@cplieger/httpwire/testing";
import { useFetch } from "./fetch-client.js";
import { ENDPOINTS, ERROR_CODES, WIRE_VERSION, eventsWait, notesRead, usersRegister } from "./client.gen.js";

const fake = createFakeServer({ endpoints: ENDPOINTS, wireVersion: WIRE_VERSION, errorCodes: ERROR_CODES });
useFetch(fake.fetch);
fake.answer(ENDPOINTS["users.register"], { id: "u1", name: "ada" }, { status: 200 });
fake.answer(ENDPOINTS["events.wait"], undefined, { status: 204 });
fake.refuse(ENDPOINTS["notes.read"], "not_found");
const show = (r: { ok: boolean; status: number; data?: unknown; code?: string }): string =>
  JSON.stringify({ ok: r.ok, status: r.status, data: r.data, code: r.code });
const ada = { body: { name: "ada" } };
console.log(show(await usersRegister(ada, { key: "00000000-0000-4000-8000-000000000001" })));
console.log(show(await eventsWait()));
console.log(show(await notesRead({ id: "n1" })));
const tryAnswer = (answer: () => void): void => {
  try {
    answer();
    console.log("answered");
  } catch (e) {
    console.log((e as Error).message);
  }
};
tryAnswer(() => fake.answer(ENDPOINTS["users.register"], { id: "u1", name: "ada" }, { status: 202 }));
tryAnswer(() => fake.answer(ENDPOINTS["events.wait"], { kind: "jobs" }, { status: 201 }));
`

func TestEndpointsFeedTheFakeServer(t *testing.T) {
	r := transportRegistry(t)
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": fakeServerMain})
	want := strings.Join([]string{
		`{"ok":true,"status":200,"data":{"id":"u1","name":"ada"}}`,
		`{"ok":true,"status":204}`,
		`{"ok":false,"status":404,"code":"not_found"}`,
		"fake server: users.register declares no status 202",
		"fake server: events.wait declares no status 201",
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

const fixtureCasesMain = `import { serveTransportCase, TRANSPORT_FIXTURE, type TransportCase } from "@cplieger/httpwire/testing";
import { clientRequest, useFetch, type ClientResult, type NotModified, type RequestOpts, type StorableSpec } from "./fetch-client.js";
import {
  ENDPOINTS, ERROR_CODES, WIRE_VERSION, eventsWait, eventsWaitEndpoint, filesRead, filesReadEndpoint, notesRead, notesReadEndpoint,
  notesSave, notesSaveEndpoint, sessionChangeEndpoint, usersRegister, usersRegisterEndpoint,
} from "./client.gen.js";

type Result = ClientResult<unknown, string> | NotModified;
type Spec = TransportCase["spec"];

// The generated call a case's spec stands for, and the spec its descriptor builds.
interface Generated {
  readonly spec: StorableSpec | undefined;
  readonly call: (o: RequestOpts) => Promise<Result>;
}

const tagOf = (h: string | undefined): string => (h !== undefined && /^"[^"]*"$/.test(h) ? h.slice(1, -1) : h ?? "");

function generated(s: Spec): Generated | undefined {
  const id = decodeURIComponent(s.path.split("/")[3] ?? "");
  switch (s.operation + " " + s.method) {
    case "notes.read GET":
      return { spec: notesReadEndpoint.request({ id }), call: (o) => notesRead({ id }, o) };
    case "notes.read HEAD": {
      const get = notesReadEndpoint.request({ id });
      const head = get === undefined ? undefined : { ...get, method: "HEAD" as const, answers: { 200: { body: "none" } } as const };
      return { spec: head, call: (o) => clientRequest<undefined, string, 200>(head, () => undefined, o) };
    }
    case "notes.save PUT": {
      const args = { id, body: s.body?.value as { text: string }, ifMatch: tagOf(s.headers?.["If-Match"]) };
      return { spec: notesSaveEndpoint.request(args), call: (o) => notesSave(args, o) };
    }
    case "users.register POST": {
      const args = { body: s.body?.value as { name: string } };
      return { spec: usersRegisterEndpoint.request(args), call: (o) => usersRegister(args, o) };
    }
    case "events.wait GET":
      return { spec: eventsWaitEndpoint.request(), call: (o) => eventsWait(o) };
    case "files.read GET":
      return { spec: filesReadEndpoint.request({ id }, s.ifNoneMatch), call: (o) => filesRead({ id }, s.ifNoneMatch, o) };
    case "session.change POST": {
      // The fixture reads this row's answer as JSON, as access's requestRaw
      // does, so only its descriptor's request facts are compared.
      const spec = sessionChangeEndpoint.request({ body: s.body?.value as { hint: string } });
      return { spec, call: () => Promise.reject(new Error("session.change has no generated call the fixture runs")) };
    }
  }
  return undefined;
}

// The members a generated descriptor owns; its codes are the derived union.
const own = (s: object): string => {
  const { method, path, operation, route, headers, body, answers, setsAccount, ifNoneMatch, replay } = s as Spec;
  return JSON.stringify({ method, path, operation, route, headers, body, answers, setsAccount, ifNoneMatch, replay });
};

// own without answers and ifNoneMatch: the request facts a hand-written
// case shares with its row's descriptor.
const shared = (s: object): string => {
  const { method, path, operation, route, headers, body, setsAccount, replay } = s as Spec;
  return JSON.stringify({ method, path, operation, route, headers, body, setsAccount, replay });
};

// A sent body as text, and the text the case's spec says goes: its JSON
// value serialized, or its bytes body's text.
const bodyOf = async (b: BodyInit | null | undefined): Promise<string | null> =>
  b === undefined || b === null ? null : b instanceof Blob ? await b.text() : String(b);
const specBody = async (s: Spec): Promise<string | null> => {
  if (s.body === undefined) return null;
  if (s.body.kind === "json") return JSON.stringify(s.body.value);
  const v: unknown = s.body.value;
  return v instanceof Blob ? await v.text() : String(v);
};

// The fixture's codes in the derived union whose flags the descriptor reads otherwise.
function flagsOff(s: Spec, g: StorableSpec): string[] {
  return s.codes.filter((c) => g.codes.includes(c) &&
    (s.noEffect.includes(c) !== g.noEffect.includes(c) || s.preLookup.includes(c) !== g.preLookup.includes(c)));
}

async function project(r: Result): Promise<Record<string, unknown>> {
  const o: Record<string, unknown> = { ok: r.ok, status: r.status };
  if (r.ok) {
    if ("notModified" in r) {
      o["notModified"] = true;
    } else if (r.data !== undefined) {
      o["data"] = r.data instanceof Blob ? await r.data.text() : r.data;
    }
    return o;
  }
  o["failure"] = r.failure;
  if (r.failure === "http") {
    Object.assign(o, { code: r.code, noEffect: r.noEffect, preLookup: r.preLookup });
    if (r.envelope.upstream !== undefined) o["upstream"] = r.envelope.upstream;
    if (r.envelope.detail !== undefined) o["detail"] = r.envelope.detail;
  }
  if (r.failure === "refused") o["code"] = r.code;
  if ("retryAfterMs" in r && r.retryAfterMs !== undefined) o["retryAfterMs"] = r.retryAfterMs;
  if ("sent" in r) o["sent"] = r.sent;
  return o;
}

// The Account-Hint an answer from this API names, null for none or a malformed one.
function hintOf(r: Result): string | null {
  const h = "headers" in r && r.headers !== undefined && !(r.ok === false && r.failure === "unexpected") ? r.headers.get("Account-Hint") : null;
  const m = h === null ? null : /^"([\x20\x21\x23-\x5b\x5d-\x7e]*)"$/.exec(h);
  return m?.[1] !== undefined && /^(?:[A-Za-z0-9_-]{21}[AQgw])?$/.test(m[1]) ? m[1] : null;
}

// The fixture's cases are written under its wireVersion and every spec here
// goes under the generated WIRE_VERSION, so the harness renames the one to
// the other at the fetch boundary, both ways, and leaves any other version
// as the case wrote it.
function renamed(h: HeadersInit | undefined, from: string, to: string): Headers {
  const out = new Headers(h);
  if (out.get("Wire-Version") === from) out.set("Wire-Version", to);
  return out;
}

const calls = { onWireChanged: 0, onAuthLost: 0, reported: 0 };
console.error = () => {
  calls.reported++;
};
const rows = Object.values(TRANSPORT_FIXTURE.endpoints).map((ep) => {
  const gen = ENDPOINTS[ep.name as keyof typeof ENDPOINTS];
  return { name: ep.name, fixture: { method: ep.method, path: ep.path, codes: ep.codes, statuses: ep.statuses },
    generated: gen === undefined ? null : { method: gen.method, path: gen.path, codes: gen.codes, statuses: gen.statuses } };
});
const cases = [];
for (const c of TRANSPORT_FIXTURE.cases) {
  Object.assign(calls, { onWireChanged: 0, onAuthLost: 0, reported: 0 });
  const throwing = c.opts?.throwingHooks === true;
  const hook = (name: "onWireChanged" | "onAuthLost") => (): void => {
    calls[name]++;
    if (throwing) throw new Error(name + " threw");
  };
  const served = serveTransportCase(c);
  const ctrl = new AbortController();
  const during = c.opts?.abort === "duringBody";
  const bodies: unknown[] = [];
  const fetchFn = (async (input: URL, init?: RequestInit) => {
    bodies.push(await bodyOf(init?.body));
    const res = await served.fetch(input, { ...init, headers: renamed(init?.headers, WIRE_VERSION, TRANSPORT_FIXTURE.wireVersion) });
    if (during) ctrl.abort();
    if (res.headers.get("Wire-Version") !== TRANSPORT_FIXTURE.wireVersion) return res;
    return new Response(res.body, { status: res.status, statusText: res.statusText, headers: renamed(res.headers, TRANSPORT_FIXTURE.wireVersion, WIRE_VERSION) });
  }) as typeof fetch;
  useFetch(fetchFn, {
    onWireChanged: hook("onWireChanged"), onAuthLost: hook("onAuthLost"), authLostCodes: c.opts?.authLostCodes ?? [],
  });
  if (c.opts?.abort === "beforeSend") ctrl.abort();
  const opts: RequestOpts = {
    signal: ctrl.signal,
    ...(c.opts?.timeoutMs === undefined ? {} : { timeoutMs: c.opts.timeoutMs }),
    ...(c.opts?.key === undefined ? {} : { key: c.opts.key }),
    ...(c.opts?.account?.expect === undefined ? {} : { expect: c.opts.account.expect }),
  };
  const g = generated(c.spec);
  const viaGenerated = g?.spec !== undefined && own(g.spec) === own(c.spec);
  const decode = TRANSPORT_FIXTURE.endpoints[c.spec.operation]?.decode ?? ((v: unknown) => v);
  const r = viaGenerated ? await g.call(opts) : await clientRequest({ ...(c.spec as unknown as StorableSpec), wire: WIRE_VERSION }, decode, opts);
  cases.push({
    name: c.name, operation: c.spec.operation, viaGenerated, generated: g?.spec === undefined ? null : own(g.spec), fixture: own(c.spec), flagsOff: g?.spec === undefined ? [] : flagsOff(c.spec, g.spec),
    sharedGenerated: g?.spec === undefined ? null : shared(g.spec), sharedFixture: shared(c.spec),
    bodies, specBody: await specBody(c.spec),
    fixtureFlags: { noEffect: c.spec.noEffect, preLookup: c.spec.preLookup, codes: c.spec.codes },
    got: await project(r), want: c.want,
    sent: served.sent.map((q) => ({ method: q.method, path: new URL(q.url).pathname, headers: Object.fromEntries(q.headers.entries()) })),
    requests: c.exchanges.map((x) => x.request),
    calls: { ...calls }, wantCalls: { onWireChanged: 0, onAuthLost: 0, reported: 0, ...c.calls },
    ...(c.hint === undefined ? {} : { checksHint: true, hint: hintOf(r), wantHint: c.hint }),
  });
}
console.log(JSON.stringify({ rows, cases, errorCodes: ERROR_CODES }));
`

type fixtureRow struct {
	Method   string         `json:"method"`
	Path     string         `json:"path"`
	Codes    []errcode.Code `json:"codes"`
	Statuses []int          `json:"statuses"`
}

type fixtureRequest struct {
	Headers map[string]string `json:"headers"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
}

type fixtureRun struct {
	Rows []struct {
		Generated *fixtureRow `json:"generated"`
		Name      string      `json:"name"`
		Fixture   fixtureRow  `json:"fixture"`
	} `json:"rows"`
	Cases []struct {
		Got             map[string]any   `json:"got"`
		Want            map[string]any   `json:"want"`
		Calls           map[string]int   `json:"calls"`
		WantCalls       map[string]int   `json:"wantCalls"`
		Hint            *string          `json:"hint"`
		WantHint        *string          `json:"wantHint"`
		Name            string           `json:"name"`
		Operation       string           `json:"operation"`
		Sent            []fixtureRequest `json:"sent"`
		Requests        []fixtureRequest `json:"requests"`
		SpecBody        any              `json:"specBody"`
		SharedGenerated *string          `json:"sharedGenerated"`
		FixtureFlags    struct {
			NoEffect  []errcode.Code `json:"noEffect"`
			PreLookup []errcode.Code `json:"preLookup"`
			Codes     []errcode.Code `json:"codes"`
		} `json:"fixtureFlags"`
		FlagsOff      []string `json:"flagsOff"`
		Bodies        []any    `json:"bodies"`
		Generated     *string  `json:"generated"`
		Fixture       string   `json:"fixture"`
		SharedFixture string   `json:"sharedFixture"`
		ViaGenerated  bool     `json:"viaGenerated"`
		ChecksHint    bool     `json:"checksHint"`
	} `json:"cases"`
	ErrorCodes map[errcode.Code]struct {
		NoEffect  bool `json:"noEffect"`
		PreLookup bool `json:"preLookup"`
	} `json:"errorCodes"`
}

// lowerKeys is h with its names lower-cased, as fetch's Headers holds them
// (RFC 9110 section 5.1: field names are case-insensitive).
func lowerKeys(h map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		out[strings.ToLower(k)] = v
	}
	return out
}

// handWritten holds the rows whose fixture spec no generated function
// writes: session.change answers its Raw JSON as json, which access's
// hand-written requestRaw reads, where wiregen's Raw row answers bytes. Its
// cases still share every request fact with the descriptor.
var handWritten = map[string]bool{"session.change": true}

// handWrittenSpecs holds the cases whose spec no generated descriptor of
// their row writes: a validator on notes.read, which is not Public (only a
// Public conditional GET takes one).
var handWrittenSpecs = map[string]bool{"a 304 without Wire-Version is unexpected": true}

// TestTransportFixtureCases runs every case of the published fixture: a
// case whose spec a generated descriptor builds goes through that generated
// function, any other (a malformed spec, a hand-written row's)
// through the testdata fetch transport, each held to its want, its
// requests, its hook calls and the hint it names.
func TestTransportFixtureCases(t *testing.T) {
	out := runHTTPWireTS(t, transportRegistry(t), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": fixtureCasesMain})
	var run fixtureRun
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	if len(run.Rows) != len(transport.Table().Endpoints) || len(run.Cases) == 0 {
		t.Fatalf("the fixture has %d rows and %d cases", len(run.Rows), len(run.Cases))
	}
	d, err := httpwire.Derive(transport.Table(), transport.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	derived := map[string][]errcode.Code{}
	for _, ep := range d.Endpoints {
		derived[ep.Name] = ep.Errors
	}
	// Every code a row can answer carries the catalog's flags, which a case
	// whose own spec states them is held to as well.
	for code, flags := range run.ErrorCodes {
		spec, ok := d.Catalog.Lookup(code)
		if !ok || flags.NoEffect != spec.NoEffect || flags.PreLookup != d.Catalog.PreLookup(code) {
			t.Errorf("ERROR_CODES %s = %+v, want the catalog's noEffect %v, preLookup %v", code, flags, spec.NoEffect, d.Catalog.PreLookup(code))
		}
	}
	for _, row := range run.Rows {
		t.Run("ENDPOINTS "+row.Name, func(t *testing.T) {
			g, f := row.Generated, row.Fixture
			if g == nil {
				t.Fatal("the generated ENDPOINTS has no entry of that name")
			}
			if g.Method != f.Method || g.Path != f.Path || !slices.Equal(g.Statuses, f.Statuses) {
				t.Errorf("generated %s %s %v, the fixture's %s %s %v", g.Method, g.Path, g.Statuses, f.Method, f.Path, f.Statuses)
			}
			if want := derived[row.Name]; !slices.Equal(g.Codes, want) {
				t.Errorf("the generated union %v, the derived row's %v", g.Codes, want)
			}
			// The fixture lists the codes its cases refuse with; a derived
			// union holds every code the row can answer.
			for _, code := range f.Codes {
				if !slices.Contains(g.Codes, code) {
					t.Errorf("the generated union %v lacks the fixture's %s", g.Codes, code)
				}
			}
		})
	}
	generated := 0
	for _, c := range run.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if c.ViaGenerated {
				generated++
			} else if c.Want["failure"] != "invalid" && !handWritten[c.Operation] && !handWrittenSpecs[c.Name] {
				t.Errorf("no generated function builds the case's spec %s; the descriptor's is %s", c.Fixture, hintText(c.Generated))
			}
			invalid := c.Want["failure"] == "invalid"
			// A hand-written case differs from its row's descriptor only in
			// what it is hand-written for, the answer's shape or a validator.
			if !c.ViaGenerated && !invalid && (c.SharedGenerated == nil || *c.SharedGenerated != c.SharedFixture) {
				t.Errorf("the case's request facts %s differ from the descriptor's %s", c.SharedFixture, hintText(c.SharedGenerated))
			}
			if !invalid && len(c.FlagsOff) != 0 {
				t.Errorf("the descriptor's noEffect and preLookup differ from the fixture's for %v", c.FlagsOff)
			}
			if !invalid {
				for _, code := range c.FixtureFlags.Codes {
					want, ok := run.ErrorCodes[code]
					if ok && (slices.Contains(c.FixtureFlags.NoEffect, code) != want.NoEffect || slices.Contains(c.FixtureFlags.PreLookup, code) != want.PreLookup) {
						t.Errorf("the case's flags for %s differ from the catalog's %+v", code, want)
					}
				}
			}
			for i, b := range c.Bodies {
				if !reflect.DeepEqual(b, c.SpecBody) {
					t.Errorf("sent body %d = %v, want the spec's %v", i, b, c.SpecBody)
				}
			}
			want := c.Want
			// The fixture's transport keeps any detail; a generated function
			// answers decode for one on a code that declares no detail type,
			// which httpwire's binder never writes.
			if code, _ := want["code"].(string); c.ViaGenerated && want["failure"] == "http" && want["detail"] != nil {
				if _, typed := d.Catalog.Detail(errcode.Code(code)); !typed {
					want = map[string]any{"ok": false, "failure": "decode", "status": want["status"]}
				}
			}
			if !reflect.DeepEqual(c.Got, want) {
				t.Errorf("answered %v, want %v", c.Got, want)
			}
			if len(c.Sent) != len(c.Requests) {
				t.Fatalf("sent %d requests, want %d", len(c.Sent), len(c.Requests))
			}
			for i, s := range c.Sent {
				w := c.Requests[i]
				if s.Method != w.Method || s.Path != w.Path || !reflect.DeepEqual(s.Headers, lowerKeys(w.Headers)) {
					t.Errorf("sent %s %s %v, want %s %s %v", s.Method, s.Path, s.Headers, w.Method, w.Path, lowerKeys(w.Headers))
				}
			}
			if !maps.Equal(c.Calls, c.WantCalls) {
				t.Errorf("hook calls %v, want %v", c.Calls, c.WantCalls)
			}
			if c.ChecksHint && !reflect.DeepEqual(c.Hint, c.WantHint) {
				t.Errorf("named the hint %s, want %s", hintText(c.Hint), hintText(c.WantHint))
			}
		})
	}
	if generated == 0 {
		t.Error("no case ran through a generated function")
	}
}

// hintText is a named hint quoted, or "none".
func hintText(h *string) string {
	if h == nil {
		return "none"
	}
	return strconv.Quote(*h)
}

// TestReferenceServes: the generated page and document start the host
// table with its reference row, which serves the page's bytes under a
// policy admitting the page's own stylesheet.
func TestReferenceServes(t *testing.T) {
	tbl := func() *httpwire.Table {
		tb := hosttable.Table()
		d := httpwire.DescriptionAdapter()
		tb.Adapters = []httpwire.AdapterUse{{Adapter: &d, Mount: []string{httpwire.DocumentRow, httpwire.ReferenceRow}, Skip: []string{httpwire.APICatalogRow}}}
		return tb
	}
	d, err := httpwire.Derive(tbl(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	dir := t.TempDir()
	docPath, pagePath := filepath.Join(dir, "openapi.json"), filepath.Join(dir, "api-reference.html")
	r := wiregen.Registry{Table: d, OpenAPI: fixtureInfo()}
	if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(docPath), wiregen.WithReferenceFiles(pagePath, filepath.Join(dir, "api-reference.md"))); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	doc, _ := os.ReadFile(docPath)
	page, _ := os.ReadFile(pagePath)
	api, err := httpwire.New(tbl(), hostBindings(), httpwire.WithSchema(doc), httpwire.WithReference(page))
	if err != nil {
		t.Fatalf("New with the generated document and page: %v", err)
	}
	w := answerOf(t, api, "/api"+httpwire.ReferencePath)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), page) {
		t.Fatalf("GET /api%s = %d with %d bytes, want 200 with the page's %d", httpwire.ReferencePath, w.Code, w.Body.Len(), len(page))
	}
	_, rest, _ := strings.Cut(string(page), "<style>")
	style, _, _ := strings.Cut(rest, "</style>")
	sum := sha256.Sum256([]byte(style))
	if want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(w.Header().Get("Content-Security-Policy"), want) {
		t.Errorf("Content-Security-Policy %q, want it to admit the page's stylesheet with %q", w.Header().Get("Content-Security-Policy"), want)
	}
}
