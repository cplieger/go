package trial

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/api"
)

const pageTS = `import { address, call, CALLS, CODES, SHAPES, watch, WORDS, type Title } from "./api.gen.ts";
const base = process.argv[2]!;
const auth = { Authorization: "Bearer full" };
const say = (what: string, v: unknown) => console.log(what + " " + JSON.stringify(v));

const list = await call("titles.list", { limit: 2, language: ["en", "fr"] }, { base, headers: auth });
if (!list.ok) throw new Error(list.code);
const first: Title = list.value.items[0]!;
say("list", [list.value.items.length, list.value.total, typeof list.value.next]);

const one = await call("titles.get", { id: first.id }, { base, headers: auth });
if (!one.ok) throw new Error(one.code);
const { name, season, language, tags } = one.value;
const saved = await call("titles.save", { id: 1, body: { name: name + "!", season, language, tags } }, { base, headers: auth, tag: one.tag! });
say("save", saved.ok ? [saved.value.name, saved.tag] : saved);
const refused = await call("titles.save", { id: 1, body: { name: "", season, language, tags } }, { base, headers: auth, tag: "2" });
say("refused", !refused.ok && refused.code === "invalid_request" ? refused.refusal.fields : refused);
const job = await call("jobs.start", { body: { title: 1 } }, { base, headers: auth });
say("job", job.ok && job.value.state);

const fake = (body: unknown): typeof fetch => async () => new Response(JSON.stringify(body));
const good = one.value as unknown as Record<string, unknown>;
const { season: _, ...lacking } = good;
say("missing", await call("titles.get", { id: 1 }, { fetch: fake(lacking) }));
say("type", await call("titles.list", {}, { fetch: fake({ items: [good, { ...good, tags: ["a", 1] }], total: 2, next: null }) }));
const word = await call("titles.get", { id: 1 }, { fetch: fake({ ...good, language: "xx" }) });
say("word", word.ok ? [word.value.language] : word);
say("dots", await call("titles.get", { id: ".." as unknown as number }, { base, headers: auth }));
say("limits", [SHAPES.TitleEdit?.f?.name, SHAPES.TitleEdit?.f?.season, SHAPES.TitleEdit?.f?.["note?"]]);
say("facts", [CALLS["titles.save"].needs, WORDS.Language, CODES.permission_needed.values]);
say("added", (await call("titles.get", { id: 1 }, { fetch: fake({ ...good, later: 1 }) })).ok);
const stored = await call("titles.set_poster", { id: 1, body: new Blob([new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]), "abc"], { type: "image/png" }) }, { base, headers: auth });
say("upload", stored.ok && stored.value);
const poster = await call("titles.poster", { id: 1 }, { base, headers: auth });
say("file", poster.ok && [poster.value.type, (await poster.value.text()).slice(-3), poster.tag?.length]);
say("address", [address("titles.poster", { id: 7 }), address("titles.list", { limit: 3, language: ["en", "fr"] }), address("shell.open", {}, "wss://here"), address("titles.poster", { id: "" as unknown as number })]);

// The line breaks after every second message; the page comes back by itself and misses none.
const notes: string[] = [];
let lines = 0, broke = 0;
await new Promise<void>((go) => {
  const breaking: typeof fetch = async (url, how) => {
    lines++;
    const res = await fetch(url, how);
    let n = 0;
    return new Response(res.body!.pipeThrough(new TransformStream<Uint8Array, Uint8Array>({
      transform(chunk, c) { c.enqueue(chunk); if (new TextDecoder().decode(chunk).includes("data:") && ++n === 2) c.terminate(); },
    })), res);
  };
  const stop = watch("notes.follow", { id: 3 }, (m) => { notes.push(m.line.split("\n")[0]!); if (notes.length === 5) { stop(); go(); } }, { base, headers: auth, fetch: breaking, broken: () => { broke++; } });
});
say("stream", [notes, lines, broke]);
let cut = 0;
const phone: typeof fetch = async (at, init) => { const res = await fetch(at, init); if (cut++ === 0) throw new Error("the line broke"); return res; };
const order = await call("orders.place", { body: { what: "tea" } }, { base, headers: auth, fetch: phone });
say("sent again", [order.ok && order.value.number, cut]);
const as = (who: string) => ({ Cookie: "session=" + who, "Sec-Fetch-Site": "same-origin" });
const hers = await call("me.get", {}, { base, headers: as("s1") });
const his = await call("orders.place", { body: { what: "in her name" } }, { base, headers: as("s2") });
say("somebody else signed in", [hers.ok && hers.value.name, his.ok ? "written" : his.code]);
say("and with a key", (await call("me.get", {}, { base, headers: auth })).ok);
say("a refusal with another status", await call("titles.get", { id: 1 }, { fetch: async () => Response.json({ code: "sign_in_needed", message: "", request_id: "1" }, { status: 502 }) }).then((r) => !r.ok && r.code));
const wrote: string[] = [];
const count = (res: () => Response): typeof fetch => async (_, init) => { wrote.push(new Headers(init?.headers).get("Idempotency-Key") ?? ""); return res(); };
const order1 = { body: { what: "tea" } };
say("cut off", [await call("orders.place", order1, { fetch: count(() => new Response("{", { status: 201 })) }).then((r) => !r.ok && r.code), wrote.length]);
say("sent away", [await call("orders.place", order1, { fetch: count(() => new Response(null, { status: 307, headers: { Location: "/elsewhere" } })) }).then((r) => !r.ok && r.code), wrote.length]);
await call("orders.place", order1, { headers: { "idempotency-key": "mine" }, fetch: count(() => new Response("{\"number\":1}")) });
say("own key", wrote.at(-1));
const round: Record<string, unknown> = {}; round.what = round;
say("circle", await call("orders.place", { body: round as unknown as { what: string } }, { fetch: count(() => new Response()) }));
say("half a refusal", await call("titles.get", { id: 1 }, { fetch: async () => new Response("{\"code\":\"tag_needed\"}", { status: 428 }) }).then((r) => !r.ok && r.code));
say("a sign-in page", await call("titles.poster", { id: 1 }, { fetch: async () => new Response("<html>", { headers: { "Content-Type": "text/html" } }) }).then((r) => !r.ok && r.code));
const places: string[] = [];
let round2 = 0;
await new Promise<void>((go) => {
  const stop = watch("notes.follow", { id: 3 }, () => { if (round2 === 2) { stop(); go(); } }, { fetch: async (at) => { places.push(String(at)); round2++; return new Response("id: \u03bb\ndata: {\"line\":\"x\"}\n\n"); } });
});
say("a place in Greek", places);
say("a broken message", await new Promise((go) => { watch("notes.follow", { id: 3 }, () => {}, { fetch: async () => new Response("data: {\n\n"), ended: (w) => go(w.ok ? "" : w.code) }); }));
say("a header nobody can send", await call("orders.place", order1, { headers: { "bad name": "x" } }).then((r) => !r.ok && [r.code, "path" in r && r.path]));
const faults: string[] = [];
process.on("uncaughtException", (e: Error) => { faults.push(e.message); });
let rounds = 0;
await new Promise<void>((go) => {
  const stop = watch("notes.follow", { id: 3 }, () => { rounds++; if (rounds === 3) { stop(); go(); } throw new Error("each"); }, { fetch: async () => new Response("data: {\"line\":\"x\"}\n\n"), broken: () => { throw new Error("broken"); } });
});
await new Promise((go) => setTimeout(go, 20));
say("a page that throws", [rounds, faults.sort()]);
const why = await new Promise<string>((go) => { watch("notes.follow", { id: 3 }, () => {}, { base, ended: (w) => go(w.ok ? "" : w.code) }); });
say("refused stream", why);
const bad = await new Promise<unknown>((go) => { watch("notes.follow", { id: 3 }, () => {}, { fetch: async () => new Response("data: {\"line\":7}\n\n"), ended: go }); });
say("wrong message", bad);
// @ts-expect-error a call that does not exist
void (() => call("titles.destroy", {}));
// @ts-expect-error a number is wanted
void (() => call("titles.get", { id: "1" }));
`

// The page's code against the running app, and against wrong answers.
func TestPage(t *testing.T) {
	t.Parallel()
	e := start(t)
	_, b, err := e.api.Generate()
	if err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("PAGE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	for name, text := range map[string][]byte{"api.gen.ts": b, "page.ts": []byte(pageTS)} {
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node here")
	}
	out, err := exec.Command(node, "--no-warnings", filepath.Join(dir, "page.ts"), e.url).CombinedOutput()
	t.Logf("%d bytes of page code\n%s", len(b), out)
	const want = `list [2,120,"string"]
save ["Title 1!","2"]
refused [{"path":"name","code":"out_of_range","min":1,"max":200}]
job "running"
missing {"ok":false,"code":"wrong_answer","path":"season","wanted":"integer","got":"missing"}
type {"ok":false,"code":"wrong_answer","path":"items[1].tags[1]","wanted":"string","got":"number"}
word ["xx"]
dots {"ok":false,"code":"wrong_input","path":"id"}
limits [{"h":200,"k":"string","l":1},{"k":"integer"},{"h":500,"k":"string","n":1}]
facts ["titles.edit",["en","fr","de"],{"permission":"string"}]
added true
upload {"bytes":11,"type":"image/png"}
file ["image/png","abc",16]
address ["/api/titles/7/poster","/api/titles?limit=3&language=en&language=fr","wss://here/api/shell",""]
stream [["note 1","note 2","note 3","note 4","note 5"],3,2]
sent again [1,2]
somebody else signed in ["Ann","other_caller"]
and with a key true
a refusal with another status "wrong_answer"
cut off ["wrong_answer",1]
sent away ["no_answer",2]
own key "mine"
circle {"ok":false,"code":"wrong_input","path":"body"}
half a refusal "wrong_answer"
a sign-in page "wrong_answer"
a place in Greek ["/api/titles/3/notes","/api/titles/3/notes?after=%CE%BB"]
a broken message "wrong_answer"
a header nobody can send ["wrong_input","headers"]
a page that throws [3,["broken","broken","each","each","each"]]
refused stream "sign_in_needed"
wrong message {"ok":false,"code":"wrong_answer","path":"line","wanted":"string","got":"number"}
`
	if err != nil || string(out) != want {
		t.Errorf("%v\nwant\n%s", err, want)
	}
	_ = api.Public
}
