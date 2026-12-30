//go:build integration

package wiregen_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// routeMain prints every ENDPOINTS row's spec route, then sends each case
// through clientRequest and prints whether it went out ("sent") or was
// refused before sending ("invalid"), then how many requests went out, and
// last the spec path of a literal "%2F" argument and the specs of a "/" and
// a "\" one.
// It follows a per-transport prelude defining sends().
const routeMain = `import { ENDPOINTS, filesGetEndpoint, notesListEndpoint, notesGetEndpoint, sessionSignInEndpoint } from "./client.gen.ts";

const args: Record<string, unknown> = {
  "notes.get": { id: "n1" }, "notes.save": { id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.1" }, "notes.delete": { id: "n1" },
  "notes.list": { limit: 2 }, "covers.get": { id: "c1" }, "files.get": { name: "a.txt" },
  "lists.live": { kind: ["notes"] }, "lists.now": { kind: ["notes"] },
  "jobs.start": { body: { kind: "x" } }, "jobs.import": { body: { kind: "x" } }, "notes.import": { body: { text: "t" } },
  "users.register": { body: { name: "n" } }, "session.sign_in": { body: { name: "n" } },
};
type Requester = { request(a: unknown): { readonly route: string } | undefined };
const endpoints = ENDPOINTS as unknown as Record<string, Requester>;
console.log(JSON.stringify(Object.fromEntries(Object.keys(endpoints).map((n) => [n, endpoints[n]!.request(args[n] ?? {})?.route ?? null]))));

const read = notesGetEndpoint.request({ id: "n1" })!;
const file = filesGetEndpoint.request({ name: "a.txt" })!;
const signIn = sessionSignInEndpoint.request({ body: { name: "n" } })!;
const cases: [string, Parameters<typeof clientRequest>[0]][] = [
  ["a read", read],
  ["a query", notesListEndpoint.request({ limit: 2 })!],
  ["a literal %2F in an argument", notesGetEndpoint.request({ id: "a%2Fb" })!],
  ["a write", signIn],
  ["the HEAD of a GET row", { ...read, method: "HEAD", answers: { 200: { body: "none" } } }],
  ["a slash in an argument", notesGetEndpoint.request({ id: "a/b" })],
  ["a backslash in an argument", notesGetEndpoint.request({ id: "a\\b" })],
  ["a dot-segment path", { ...read, path: "/api/notes/x/../../files/a.txt" }],
  ["an encoded dot-segment path", { ...read, path: "/api/notes/%2E%2e/files/a.txt" }],
  ["another row's route", { ...file, route: read.route }],
  ["another row's path", { ...read, path: file.path }],
  ["a method its route does not name", { ...read, method: "DELETE" }],
  ["a HEAD on a write's route", { ...signIn, method: "HEAD" }],
  ["an empty argument segment", { ...read, path: "/api/notes/" }],
  ["an extra segment", { ...read, path: "/api/notes/n1/x" }],
  ["a path off the origin", { ...read, path: "//other.test/api/notes/n1" }],
  ["a path with userinfo", { ...read, path: "//u:p@fixture.test/api/notes/n1" }],
  ["no route", { ...read, route: undefined } as unknown as typeof read],
  ["a route without a path", { ...read, route: "GET" }],
];
const before = sends();
for (const [name, spec] of cases) {
  const r = await clientRequest(spec, () => undefined);
  console.log(name, !r.ok && r.failure === "invalid" ? "invalid" : "sent");
}
console.log(sends() - before);
console.log(JSON.stringify([
  notesGetEndpoint.request({ id: "a%2Fb" })?.path ?? null,
  notesGetEndpoint.request({ id: "a/b" }) ?? null,
  notesGetEndpoint.request({ id: "a\\b" }) ?? null,
]));
`

// routePreludes set up each testdata transport for routeMain, answering
// every request with a bodiless 204 under the Wire-Version it was sent with.
var routePreludes = map[string]string{
	"api-client.ts": `import { clientRequest, marked, recorded, respondWith } from "./api-client.ts";
respondWith(() => marked({ status: 204 }));
const sends = (): number => recorded.length;
`,
	"fetch-client.ts": `import { clientRequest, useFetch } from "./fetch-client.ts";
// Each answer carries the Wire-Version a write was sent under, so it
// counts as this API's whichever generated client sent it.
const wireOf = (init?: RequestInit): string => new Headers(init?.headers).get("Wire-Version") ?? "1.0";
let sent = 0;
useFetch(async (_url, init) => {
  sent++;
  return new Response(null, { status: 204, headers: { "Wire-Version": wireOf(init) } });
});
const sends = (): number => sent;
`,
}

// TestSpecRoute: every descriptor's spec carries route, its row's method and
// the path pattern the document lists the operation under; a transport
// sends a spec only when its method and the path as URL parsing resolves it,
// dot segments included, match that route (a HEAD its GET row's), and
// answers invalid with nothing sent otherwise (WHATWG URL's path parser
// for the dot segments). A path argument holding "/" or "\" has no spec,
// since the gates refuse its encoding, while the literal text "%2F" is
// escaped to "%252F" and sent.
func TestSpecRoute(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list", "notes.save", "notes.delete", "notes.recent", "jobs.import", "notes.import",
		"archive.export", "keys.rotate", "session.sign_in", "session.callback", "session.ticket", "document.api_catalog"))
	doc := tableDoc(t, d)
	want := map[string]any{}
	for _, ep := range tableRows(d) {
		path, op := operationAt(doc, &ep)
		if op == nil {
			t.Fatalf("the document has no operation %s", ep.Name)
		}
		if path != d.Path(&ep) {
			t.Fatalf("the document lists %s under %q, want %q", ep.Name, path, d.Path(&ep))
		}
		want[ep.Name] = ep.Method + " " + path
	}
	sent := []string{"a read", "a query", "a literal %2F in an argument", "a write", "the HEAD of a GET row"}
	invalid := []string{
		"a slash in an argument", "a backslash in an argument", "a dot-segment path", "an encoded dot-segment path", "another row's route", "another row's path",
		"a method its route does not name", "a HEAD on a write's route", "an empty argument segment", "an extra segment",
		"a path off the origin", "a path with userinfo", "no route", "a route without a path",
	}
	var lines []string
	for _, c := range sent {
		lines = append(lines, c+" sent")
	}
	for _, c := range invalid {
		lines = append(lines, c+" invalid")
	}
	lines = append(lines, "5", `["/api/notes/a%252Fb",null,null]`)
	for _, transport := range transportFiles {
		t.Run(transport, func(t *testing.T) {
			_, out := transportClient(t, tableRegistry(t, d), transport, routePreludes[transport]+routeMain)
			first, rest, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\n")
			var routes map[string]any
			if err := json.Unmarshal([]byte(first), &routes); err != nil {
				t.Fatalf("node output %q: %v", out, err)
			}
			if !maps.Equal(routes, want) {
				t.Errorf("routes = %v, want %v", routes, want)
			}
			if got := strings.Split(rest, "\n"); !slices.Equal(got, lines) {
				t.Errorf("cases:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(lines, "\n"))
			}
		})
	}
}
