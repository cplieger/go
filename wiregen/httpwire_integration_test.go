//go:build integration

package wiregen_test

import (
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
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
	d, err := httpwire.Derive(transport.Table(), nil)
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
useFetch(fake.fetch, WIRE_VERSION);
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
  ENDPOINTS, eventsWait, eventsWaitEndpoint, filesRead, filesReadEndpoint, notesRead, notesReadEndpoint,
  notesSave, notesSaveEndpoint, usersRegister, usersRegisterEndpoint,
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
  }
  return undefined;
}

// The members a generated descriptor owns; its codes are the derived union.
const own = (s: object): string => {
  const { method, path, operation, route, headers, body, answers, setsAccount, ifNoneMatch, replay } = s as Spec;
  return JSON.stringify({ method, path, operation, route, headers, body, answers, setsAccount, ifNoneMatch, replay });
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

// "The expected account": the hint an answer from this API names, null for none or a malformed one.
function hintOf(r: Result): string | null {
  const h = "headers" in r && r.headers !== undefined && !(r.ok === false && r.failure === "unexpected") ? r.headers.get("Account-Hint") : null;
  const m = h === null ? null : /^"([\x20\x21\x23-\x5b\x5d-\x7e]*)"$/.exec(h);
  return m?.[1] !== undefined && /^(?:[A-Za-z0-9_-]{21}[AQgw])?$/.test(m[1]) ? m[1] : null;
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
  const fetchFn = (async (input: URL, init?: RequestInit) => {
    const res = await served.fetch(input, init);
    if (during) ctrl.abort();
    return res;
  }) as typeof fetch;
  useFetch(fetchFn, TRANSPORT_FIXTURE.wireVersion, {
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
  const r = viaGenerated ? await g.call(opts) : await clientRequest(c.spec as unknown as StorableSpec, decode, opts);
  cases.push({
    name: c.name, operation: c.spec.operation, viaGenerated, generated: g?.spec === undefined ? null : own(g.spec), fixture: own(c.spec), flagsOff: viaGenerated ? flagsOff(c.spec, g.spec!) : [],
    got: await project(r), want: c.want,
    sent: served.sent.map((q) => ({ method: q.method, path: new URL(q.url).pathname, headers: Object.fromEntries(q.headers.entries()) })),
    requests: c.exchanges.map((x) => x.request),
    calls: { ...calls }, wantCalls: { onWireChanged: 0, onAuthLost: 0, reported: 0, ...c.calls },
    ...(c.hint === undefined ? {} : { checksHint: true, hint: hintOf(r), wantHint: c.hint }),
  });
}
console.log(JSON.stringify({ rows, cases }));
`

type fixtureRow struct {
	Method   string   `json:"method"`
	Path     string   `json:"path"`
	Codes    []string `json:"codes"`
	Statuses []int    `json:"statuses"`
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
		Got          map[string]any   `json:"got"`
		Want         map[string]any   `json:"want"`
		Calls        map[string]int   `json:"calls"`
		WantCalls    map[string]int   `json:"wantCalls"`
		Hint         *string          `json:"hint"`
		WantHint     *string          `json:"wantHint"`
		Name         string           `json:"name"`
		Operation    string           `json:"operation"`
		Sent         []fixtureRequest `json:"sent"`
		Requests     []fixtureRequest `json:"requests"`
		FlagsOff     []string         `json:"flagsOff"`
		Generated    *string          `json:"generated"`
		Fixture      string           `json:"fixture"`
		ViaGenerated bool             `json:"viaGenerated"`
		ChecksHint   bool             `json:"checksHint"`
	} `json:"cases"`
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
// hand-written requestRaw reads, where wiregen's Raw row answers bytes.
var handWritten = map[string]bool{"session.change": true}

// handWrittenSpecs holds the cases whose spec no generated descriptor of
// their row writes: a validator on notes.read, which is not Public (owner
// ruling R5 gives only a Public conditional GET one).
var handWrittenSpecs = map[string]bool{"a 304 without Wire-Version is unexpected": true}

// TestTransportFixtureCases runs every case of the published fixture: a
// case whose spec a generated descriptor builds goes through that generated
// function, any other (rule 1's malformed specs, a hand-written row's)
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
	for _, row := range run.Rows {
		t.Run("ENDPOINTS "+row.Name, func(t *testing.T) {
			g, f := row.Generated, row.Fixture
			if g == nil {
				t.Fatal("the generated ENDPOINTS has no entry of that name")
			}
			if g.Method != f.Method || g.Path != f.Path || !slices.Equal(g.Statuses, f.Statuses) {
				t.Errorf("generated %s %s %v, the fixture's %s %s %v", g.Method, g.Path, g.Statuses, f.Method, f.Path, f.Statuses)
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
			if len(c.FlagsOff) != 0 {
				t.Errorf("the descriptor's noEffect and preLookup differ from the fixture's for %v", c.FlagsOff)
			}
			if !reflect.DeepEqual(c.Got, c.Want) {
				t.Errorf("answered %v, want %v", c.Got, c.Want)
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
