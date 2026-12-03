//go:build integration

package wiregen_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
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
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./fetch-client.js"))
	return r
}

func TestClientTypeChecksAgainstHTTPWire(t *testing.T) {
	r := tableRegistry(t, derivedTable(t))
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.js"))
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
import { prepare, useFetch, type EndpointSpec } from "./fetch-client.js";
import { ENDPOINTS, ERROR_CODES, WIRE_VERSION, eventsWait, notesRead, usersRegister, usersRegisterEndpoint } from "./client.gen.js";

const attemptFor = async (key: string, spec: EndpointSpec) => {
  const request = await prepare(spec, WIRE_VERSION);
  const state = {
    key, account: "acct", binding: request.binding, revision: 1,
    phase: "pending" as const, resends: 0, out: "send" as const, nonce: "n-1", unknownSeen: false, retry: false,
  };
  return { state, request };
};
const fake = createFakeServer({ endpoints: ENDPOINTS, wireVersion: WIRE_VERSION, errorCodes: ERROR_CODES });
useFetch(fake.fetch, WIRE_VERSION);
fake.answer(ENDPOINTS["users.register"], { id: "u1", name: "ada" }, { status: 200 });
fake.answer(ENDPOINTS["events.wait"], undefined, { status: 204 });
fake.refuse(ENDPOINTS["notes.read"], "not_found");
const show = (r: { ok: boolean; status: number; data?: unknown; code?: string }): string =>
  JSON.stringify({ ok: r.ok, status: r.status, data: r.data, code: r.code });
const ada = { body: { name: "ada" } };
console.log(show(await usersRegister(ada, { attempt: await attemptFor("00000000-0000-4000-8000-000000000001", usersRegisterEndpoint.request(ada)) })));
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
import { prepare, useFetch, type EndpointSpec } from "./fetch-client.js";
import { ENDPOINTS, eventsWait, notesRead, notesSave, usersRegister, usersRegisterEndpoint } from "./client.gen.js";

const attemptFor = async (key: string, spec: EndpointSpec) => {
  const request = await prepare(spec, TRANSPORT_FIXTURE.wireVersion);
  const state = {
    key, account: "acct", binding: request.binding, revision: 1,
    phase: "pending" as const, resends: 0, out: "send" as const, nonce: "n-1", unknownSeen: false, retry: false,
  };
  return { state, request };
};

type Result = { ok: boolean; status: number; data?: unknown; failure?: string; code?: string };
const calls: Record<string, (c: TransportCase) => Promise<Result>> = {
  "notes.read": (c) => notesRead({ id: c.params["id"] ?? "" }),
  "notes.save": (c) => notesSave({ id: c.params["id"] ?? "", body: c.body as { text: string }, ifMatch: c.tag ?? "" }),
  "users.register": async (c) => {
    const args = { body: c.body as { name: string } };
    return usersRegister(args, { attempt: await attemptFor(c.key ?? "", usersRegisterEndpoint.request(args)) });
  },
  "events.wait": () => eventsWait(),
};
const rows = Object.values(TRANSPORT_FIXTURE.endpoints).map((ep) => {
  const gen = ENDPOINTS[ep.name as keyof typeof ENDPOINTS];
  return { name: ep.name, fixture: { method: ep.method, path: ep.path, codes: ep.codes, statuses: ep.statuses },
    generated: gen === undefined ? null : { method: gen.method, path: gen.path, codes: gen.codes, statuses: gen.statuses } };
});
const cases = [];
for (const c of TRANSPORT_FIXTURE.cases) {
  const served = serveTransportCase(c);
  useFetch(served.fetch, TRANSPORT_FIXTURE.wireVersion);
  const call = calls[c.row];
  if (call === undefined) {
    throw new Error("no generated function for " + c.row);
  }
  const r = await call(c);
  const got: Result = { ok: r.ok, status: r.status };
  if (r.data !== undefined) got.data = r.data;
  if (r.failure !== undefined) got.failure = r.failure;
  if (r.code !== undefined) got.code = r.code;
  const sent = served.sent.map((q) => ({
    method: q.method, path: new URL(q.url).pathname, headers: Object.fromEntries(q.headers.entries()),
  }));
  cases.push({ name: c.name, got, want: c.want, sent, request: c.request ?? null });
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
		Got     map[string]any   `json:"got"`
		Want    map[string]any   `json:"want"`
		Request *fixtureRequest  `json:"request"`
		Name    string           `json:"name"`
		Sent    []fixtureRequest `json:"sent"`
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

// noteWant holds the cases whose published want (decode) client-contract
// rules 8 and 9 make refused, status and code kept, and unexpected; the
// fixture's update to those rules empties it.
var noteWant = map[string]map[string]any{
	"register refused with a code outside its union is decode": {"ok": false, "status": float64(412), "failure": "refused", "code": "stale_version"},
	"read refused with a body that is no envelope is decode":   {"ok": false, "status": float64(500), "failure": "unexpected"},
}

func TestTransportFixtureCases(t *testing.T) {
	out := runHTTPWireTS(t, transportRegistry(t), map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": fixtureCasesMain})
	var run fixtureRun
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	if len(run.Rows) != 4 || len(run.Cases) == 0 {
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
	for _, c := range run.Cases {
		t.Run(c.Name, func(t *testing.T) {
			want := c.Want
			if w, ok := noteWant[c.Name]; ok {
				if c.Want["failure"] != "decode" {
					t.Errorf("the published fixture now wants %v: drop the case from noteWant", c.Want)
				}
				want = w
			}
			if !reflect.DeepEqual(c.Got, want) {
				t.Errorf("the generated function answered %v, want %v", c.Got, want)
			}
			if c.Request == nil {
				if len(c.Sent) != 0 {
					t.Errorf("sent %v, want nothing sent", c.Sent)
				}
				return
			}
			if len(c.Sent) != 1 {
				t.Fatalf("sent %d requests, want one", len(c.Sent))
			}
			s, w := c.Sent[0], c.Request
			if s.Method != w.Method || s.Path != w.Path || !reflect.DeepEqual(s.Headers, lowerKeys(w.Headers)) {
				t.Errorf("sent %s %s %v, want %s %s %v", s.Method, s.Path, s.Headers, w.Method, w.Path, lowerKeys(w.Headers))
			}
		})
	}
}
