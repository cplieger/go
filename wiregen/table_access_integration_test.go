//go:build integration

package wiregen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
)

// httpwireHooks resolves @cplieger/httpwire to httpwire-headers.ts beside
// it, a copy of the installed package's headers.ts: node strips no types
// under node_modules
// (https://nodejs.org/api/typescript.html#type-stripping-in-dependencies),
// and the formatters are all a client imports from the package.
const httpwireHooks = `import { registerHooks } from "node:module";
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "@cplieger/httpwire") {
      return { url: new URL("./httpwire-headers.ts", import.meta.url).href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  },
});
`

// recordedClient generates r's client over the recording transport beside
// main.ts and the installed package's formatters, runs main.ts under node
// and answers the directory and node's output.
func recordedClient(t *testing.T, r *testRegistry, main string, opts ...wiregen.Option) (string, string) {
	t.Helper()
	headers, err := os.ReadFile(filepath.Join(packages(t), "@cplieger", "httpwire", "src", "headers.ts"))
	if err != nil {
		t.Fatal(err)
	}
	transport, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	r.opts = append(slices.Clone(r.opts), append([]wiregen.Option{wiregen.WithTransportImport("./api-client.ts")}, opts...)...)
	dir := nodeModules(t, t.Context(), r, map[string]string{
		"api-client.ts":       string(transport),
		"decoders.gen.js":     "export * from \"./decoders.gen.ts\";\n",
		"httpwire-headers.ts": string(headers),
		"hooks.mjs":           httpwireHooks,
		"main.ts":             main,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./hooks.mjs", "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return dir, string(out)
}

// keyedState is a pending ActionState as client-contract's "The action
// state" declares it, with the attempt a Keyed call passes; tsc reads it.
const keyedState = `const binding = { wire: "0123456789abcdef", destination: "http://fixture.test", operation: "jobs.start", request: "d" };
const state = {
  key: "00000000-0000-4000-8000-000000000000", account: "acct", binding, revision: 3,
  phase: "pending" as const, resends: 0, out: "send" as const, nonce: "n-1", unknownSeen: false, retry: false,
};
const attempt = { state, request: { binding } };
`

// keyedPrelude prepares attempts through the recording transport, as an
// initiator does with httpwire's prepare, and prints a result's own
// settlement fields.
const keyedPrelude = `import { outcomeOf, prepare, recorded, recordedOpts, respondWith, useWire, type Prepared } from "./api-client.ts";
import { jobsStart, jobsStartEndpoint, notesSave, notesSaveEndpoint } from "./client.gen.ts";
const WIRE = "0123456789abcdef";
useWire(WIRE);
const pending = (request: Prepared, phase: "pending" | "done" = "pending") => ({
  state: {
    key: "00000000-0000-4000-8000-000000000000", account: "acct", binding: request.binding, revision: 3,
    phase, resends: 0, out: "send" as const, nonce: "n-1", unknownSeen: false, retry: false,
  },
  request,
});
type Shown = { ok: boolean; status: number; failure?: string; attempt?: { key: string; account: string; binding: { operation: string }; revision: number; nonce: string } };
const show = (r: Shown | undefined): string => r === undefined ? "none" : JSON.stringify({
  ok: r.ok, status: r.status, failure: r.failure,
  attempt: r.attempt && { key: r.attempt.key, account: r.attempt.account, operation: r.attempt.binding.operation, revision: r.attempt.revision, nonce: r.attempt.nonce },
});
const startArgs = { body: { kind: "x" } };
const start = pending(await prepare(jobsStartEndpoint.request(startArgs), WIRE));
const saveArgs = { id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.7" };
const save = pending(await prepare(notesSaveEndpoint.request(saveArgs)!, WIRE));
`

const keyedMain = keyedPrelude + `respondWith(() => ({ status: 202, body: { id: "j1" } }));
const started = await jobsStart(startArgs, { attempt: start });
console.log(show(started));
console.log(JSON.stringify(recorded.at(-1)?.headers ?? null));
console.log(recordedOpts.at(-1)?.attempt === start);
console.log(show(await notesSave({ ...saveArgs, id: ".." }, { attempt: save })));
console.log(show(await notesSave({ ...saveArgs, ifMatch: "W/x" }, { attempt: save })));
console.log(show(await notesSave(saveArgs, { attempt: start })));
console.log(show(await notesSave(saveArgs, { attempt: pending(save.request, "done") })));
console.log(recorded.length);
respondWith(() => ({ status: 200, body: { id: "n1", text: "t", tag: "0123456789abcdef.8" } }));
console.log((await notesSave(saveArgs, { attempt: save })).ok);
console.log(JSON.stringify(recorded.at(-1)?.headers));
const body = { text: "before" };
const edit = pending(await prepare(notesSaveEndpoint.request({ ...saveArgs, body })!, WIRE));
body.text = "after";
await notesSave({ ...saveArgs, body }, { attempt: edit });
console.log(JSON.stringify(recorded.at(-1)?.body));
console.log(recorded.length);
`

// keyedSave makes notes.save Keyed too, so a Keyed row has a path argument
// and a formatted tag that request() can refuse.
func keyedSave(tbl *httpwire.Table) {
	for i := range tbl.Endpoints {
		if tbl.Endpoints[i].Name == "notes.save" {
			tbl.Endpoints[i].Keyed = true
		}
	}
}

// TestKeyedRowSendsNoKey: a Keyed row's function takes the action's attempt
// and no key, since Idempotency-Key is among the names the transport sets
// from the attempt's state (client-contract rule 1); every result of a
// keyed call names the attempt, a refused argument's invalid included, and
// sends the request prepared for it.
func TestKeyedRowSendsNoKey(t *testing.T) {
	t.Run("the attempt", func(t *testing.T) {
		_, out := recordedClient(t, tableRegistry(t, derivedTable(t, keyedSave)), keyedMain)
		stamp := func(op string) string {
			return `"attempt":{"key":"00000000-0000-4000-8000-000000000000","account":"acct","operation":"` + op + `","revision":3,"nonce":"n-1"}`
		}
		invalid := `{"ok":false,"status":0,"failure":"invalid",`
		want := []string{
			`{"ok":true,"status":202,` + stamp("jobs.start") + `}`,
			"null",
			"true",
			// A refused argument and an attempt prepared for another
			// operation are invalid, sent nowhere, stamped with the attempt;
			// a state not pending names none (client-contract rule 1).
			invalid + stamp("notes.save") + `}`,
			invalid + stamp("notes.save") + `}`,
			invalid + stamp("jobs.start") + `}`,
			`{"ok":false,"status":0,"failure":"invalid"}`,
			"1",
			"true",
			`{"If-Match":"\"0123456789abcdef.7\""}`,
			// The prepared bytes go, not the value edited since.
			`{"kind":"json","value":{"text":"before"}}`,
			"3",
		}
		if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("node output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("the arguments", func(t *testing.T) {
		client := mustGen(t, tableRegistry(t, derivedTable(t)).clientFile)
		for _, s := range []string{
			"import { ifMatchHeader } from \"@cplieger/httpwire\";\n",
			"  readonly ifMatch: string;\n",
			"ifMatchHeader(args.ifMatch)",
			"export function jobsStart(args: JobsStartArgs, opts: KeyedOpts): globalThis.Promise<KeyedResult<Job, JobsStartError, 202>> {\n",
		} {
			if !strings.Contains(client, s) {
				t.Errorf("the client holds no %q", s)
			}
		}
		// ERROR_CODES' remediations still name the header; only the argument
		// and the header request() set are gone.
		for _, s := range []string{"idempotencyKey", `headers["Idempotency-Key"]`} {
			if strings.Contains(client, s) {
				t.Errorf("the client still holds %q", s)
			}
		}
	})
	t.Run("a key argument", func(t *testing.T) {
		tscRefuses(t, httpwireProject(t, apiClientRegistry(t), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { jobsStart } from "./client.gen.js";
` + keyedState + `export const r = jobsStart({ body: { kind: "x" }, idempotencyKey: "k1" }, { attempt });
`,
		}), "idempotencyKey")
	})
	t.Run("no attempt", func(t *testing.T) {
		tscRefuses(t, httpwireProject(t, apiClientRegistry(t), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { jobsStart } from "./client.gen.js";
export const r = jobsStart({ body: { kind: "x" } });
`,
		}), "Expected 2 arguments")
	})
	t.Run("no IfMatch row", func(t *testing.T) {
		d := derivedTable(t, noFormatterRows)
		if client := mustGen(t, tableRegistry(t, d).clientFile); strings.Contains(client, "@cplieger/httpwire") {
			t.Errorf("the client imports @cplieger/httpwire with no row using it:\n%s", client)
		}
	})
}

const settleMain = keyedPrelude + `const refused = await notesSave({ ...saveArgs, id: ".." }, { attempt: save });
console.log(show(outcomeOf(refused)?.attempt === undefined ? undefined : { ok: false, status: 0, attempt: outcomeOf(refused)?.attempt }));
console.log(outcomeOf({ ...refused }) === undefined);
const unstamped = await notesSave({ ...saveArgs, id: ".." }, { attempt: { state: { ...save.state, nonce: undefined }, request: save.request } });
console.log(outcomeOf(unstamped)?.attempt === undefined);
console.log(recorded.length);
`

// TestKeyedRefusalSettles: a Keyed call's refused argument comes back as a
// result the transport registered with the attempt (key, account, binding,
// revision and nonce), so outcomeOf finds it; a copy of it and a pending
// state without a nonce name no attempt (client-contract "ClientResult").
func TestKeyedRefusalSettles(t *testing.T) {
	_, out := recordedClient(t, tableRegistry(t, derivedTable(t, keyedSave)), settleMain)
	want := strings.Join([]string{
		`{"ok":false,"status":0,"attempt":{"key":"00000000-0000-4000-8000-000000000000","account":"acct","operation":"notes.save","revision":3,"nonce":"n-1"}}`,
		"true",
		"true",
		"0",
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

const expectMain = `import { recordedOpts, respondWith } from "./api-client.ts";
import { notesRead } from "./client.gen.ts";
respondWith(() => ({ status: 200, body: { id: "n1", text: "t", tag: "0123456789abcdef.1" } }));
const expect = { account: "acct", generation: 2 };
console.log((await notesRead({ id: "n1" }, { expect })).ok);
console.log(recordedOpts.at(-1)?.expect === expect);
`

// TestClientOptsExpect: ClientOpts carries the expected account, which the
// function hands the transport unchanged (client-contract "The expected
// account": a write passes opts.expect, a read may).
func TestClientOptsExpect(t *testing.T) {
	t.Run("forwarded", func(t *testing.T) {
		_, out := recordedClient(t, tableRegistry(t, derivedTable(t)), expectMain)
		if out != "true\ntrue\n" {
			t.Errorf("node output %q, want the read answered and expect forwarded as given", out)
		}
	})
	t.Run("typed", func(t *testing.T) {
		dir := httpwireProject(t, apiClientRegistry(t), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { notesSave } from "./client.gen.js";
export const r = notesSave({ id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.1" }, { expect: { account: "acct", generation: 0 } });
`,
		})
		if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
			t.Errorf("tsc refused a call passing expect: %v\n%s", err, out)
		}
	})
}

// apiClientRegistry is the fixture table's client over the recording
// transport, for a type check against the installed packages.
func apiClientRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := tableRegistry(t, derivedTable(t))
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.js"))
	return r
}
