//go:build integration

package wiregen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
)

// recordedClient is transportClient over the recording transport.
func recordedClient(t *testing.T, r *testRegistry, main string, opts ...wiregen.Option) (string, string) {
	t.Helper()
	return transportClient(t, r, "api-client.ts", main, opts...)
}

// transportClient generates r's client over the testdata transport named
// transport beside main.ts and the installed @cplieger packages, runs
// main.ts under node and answers the directory and node's output.
func transportClient(t *testing.T, r *testRegistry, transport, main string, opts ...wiregen.Option) (string, string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "client", transport))
	if err != nil {
		t.Fatal(err)
	}
	r.opts = append(slices.Clone(r.opts), opts...)
	dir := nodeModules(t, t.Context(), r, map[string]string{
		transport: string(src),
		"main.ts": main,
	})
	if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(packages(t), "@cplieger"), filepath.Join(dir, "node_modules", "@cplieger")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return dir, string(out)
}

// keyMain calls Keyed and unkeyed rows with and without a key, after a
// prelude that defines sends() and lastHeaders() over one transport, and
// prints each result and the headers that went out.
const keyMain = `import { jobsStart, jobsStartEndpoint, notesRead, notesSave } from "./client.gen.ts";
const show = (r: { ok: boolean; status: number; failure?: string }): string => JSON.stringify({ ok: r.ok, status: r.status, failure: r.failure });
const K = "00000000-0000-4000-8000-000000000000";
const args = { body: { kind: "x" } };
for (const key of ["AAAAAAAAAAAAAAAAAAAAAA", K, "k".repeat(255)]) {
  console.log(show(await jobsStart(args, { key, expect: "acct" })), lastHeaders()?.get("Idempotency-Key") === '"' + key + '"', lastHeaders()?.get("Account-Expect"));
}
await jobsStart(args, { key: K, expect: "" });
console.log(lastHeaders()?.get("Account-Expect"));
await jobsStart(args, { key: K });
console.log(lastHeaders()?.get("Account-Expect"));
await notesRead({ id: "n1" }, { expect: "acct" });
console.log(lastHeaders()?.get("Account-Expect"), lastHeaders()?.get("Idempotency-Key"));
const before = sends();
const save = { id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.1" };
const refused = [
  ["no key", () => jobsStart(args)],
  ["an empty key", () => jobsStart(args, { key: "" })],
  ["a 21-character key", () => jobsStart(args, { key: "A".repeat(21) })],
  ["a 256-character key", () => jobsStart(args, { key: "k".repeat(256) })],
  ["a key outside base64url", () => jobsStart(args, { key: "AAAAAAAAAAAAAAAAAAAAA+" })],
  ["a key on an unkeyed write", () => notesSave(save, { key: K })],
  ["a key on a read", () => notesRead({ id: "n1" }, { key: K })],
  ["an expect no sf-string holds", () => jobsStart(args, { key: K, expect: "a\u0001" })],
  ["setsAccount with replay", () => clientRequest({ ...jobsStartEndpoint.request(args)!, setsAccount: true }, jobsStartEndpoint.decode, { key: K })],
  ["replay with a bytes body", () => clientRequest({ ...jobsStartEndpoint.request(args)!, body: { kind: "bytes", value: new Blob([]), type: "image/png" } }, jobsStartEndpoint.decode, { key: K })],
];
for (const [name, call] of refused) {
  console.log(name, show(await call()));
}
console.log(sends() - before);
`

// keyPreludes set up each testdata transport for keyMain: the recording
// one answers from its responder, the fetch one through a stub fetch.
var keyPreludes = map[string]string{
	"api-client.ts": `import { clientRequest, json, marked, recorded, respondWith, sentHeaders } from "./api-client.ts";
respondWith(() => marked(json({ status: 202, body: { id: "j1" } })));
const sends = (): number => recorded.length;
const lastHeaders = (): Headers | undefined => sentHeaders.at(-1);
`,
	"fetch-client.ts": `import { clientRequest, useFetch } from "./fetch-client.ts";
// Each answer carries the Wire-Version a write was sent under, so it
// counts as this API's whichever generated client sent it.
const wireOf = (init?: RequestInit): string => new Headers(init?.headers).get("Wire-Version") ?? "0123456789abcdef";
const sent: Headers[] = [];
useFetch(async (_url, init) => {
  sent.push(new Headers(init?.headers));
  return new Response(JSON.stringify({ id: "j1" }), { status: 202, headers: { "Content-Type": "application/json", "Wire-Version": wireOf(init) } });
});
const sends = (): number => sent.length;
const lastHeaders = (): Headers | undefined => sent.at(-1);
`,
}

// TestKeyedRowSendsKey: a Keyed row's function sends opts.key as an
// sf-string Idempotency-Key and opts.expect as Account-Expect; a Keyed call
// without a well-formed key (22 to 255 base64url characters), an unkeyed
// call with one, an expect no sf-string holds and a spec with both
// setsAccount and replay are invalid with nothing sent (RFC 9651 3.3.3).
func TestKeyedRowSendsKey(t *testing.T) {
	invalid := ` {"ok":false,"status":0,"failure":"invalid"}`
	want := []string{
		`{"ok":true,"status":202} true "acct"`,
		`{"ok":true,"status":202} true "acct"`,
		`{"ok":true,"status":202} true "acct"`,
		`""`,
		"null",
		`"acct" null`,
		"no key" + invalid,
		"an empty key" + invalid,
		"a 21-character key" + invalid,
		"a 256-character key" + invalid,
		"a key outside base64url" + invalid,
		"a key on an unkeyed write" + invalid,
		"a key on a read" + invalid,
		"an expect no sf-string holds" + invalid,
		"setsAccount with replay" + invalid,
		"replay with a bytes body" + invalid,
		"0",
	}
	for _, transport := range transportFiles {
		t.Run(transport, func(t *testing.T) {
			_, out := transportClient(t, tableRegistry(t, derivedTable(t, withRowsNamed("notes.save"))), transport, keyPreludes[transport]+keyMain)
			if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); !slices.Equal(got, want) {
				t.Errorf("node output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	t.Run("the arguments", func(t *testing.T) {
		client := mustGen(t, tableRegistry(t, derivedTable(t, withRowsNamed("notes.save"))).clientFile)
		for _, s := range []string{
			"import { ifMatchHeader } from \"@cplieger/httpwire\";\n",
			"  readonly ifMatch: string;\n",
			"ifMatchHeader(args.ifMatch)",
			"export function jobsStart(args: JobsStartArgs, opts?: ClientOpts): globalThis.Promise<ClientResult<Job, JobsStartError, 202>> {\n",
		} {
			if !strings.Contains(client, s) {
				t.Errorf("the client holds no %q", s)
			}
		}
		// ERROR_CODES' remediations still name the header; no argument or
		// request() header carries the key.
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
export const r = jobsStart({ body: { kind: "x" }, idempotencyKey: "k1" }, { key: "00000000-0000-4000-8000-000000000000" });
`,
		}), "idempotencyKey")
	})
	t.Run("the options", func(t *testing.T) {
		dir := httpwireProject(t, apiClientRegistry(t), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { jobsStart, notesSave, type ClientOpts } from "./client.gen.js";
const opts: ClientOpts = { key: "00000000-0000-4000-8000-000000000000", expect: "acct" };
export const r = [jobsStart({ body: { kind: "x" } }, opts), notesSave({ id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.1" }, { expect: "" })];
`,
		})
		if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
			t.Errorf("tsc refused calls passing key and expect as strings: %v\n%s", err, out)
		}
	})
	t.Run("no IfMatch row", func(t *testing.T) {
		d := derivedTable(t, noFormatterRows)
		if client := mustGen(t, tableRegistry(t, d).clientFile); strings.Contains(client, "@cplieger/httpwire") {
			t.Errorf("the client imports @cplieger/httpwire with no row using it:\n%s", client)
		}
	})
}

// apiClientRegistry is the fixture table's client over the recording
// transport, for a type check against the installed packages.
func apiClientRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.save")))
	return r
}
