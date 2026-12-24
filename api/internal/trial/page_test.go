package trial

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/api"
)

const pageTS = `import { call, CALLS, CODES, WORDS, type Title } from "./api.gen.ts";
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
say("facts", [CALLS["titles.save"].needs, WORDS.Language, CODES.permission_needed.values]);
say("added", (await call("titles.get", { id: 1 }, { fetch: fake({ ...good, later: 1 }) })).ok);
// @ts-expect-error a call that does not exist
void (() => call("titles.destroy", {}));
// @ts-expect-error a number is wanted
void (() => call("titles.get", { id: "1" }));
`

// The page's code against the running app, and against wrong answers.
func TestPage(t *testing.T) {
	e := start(t)
	b, err := e.api.TypeScript()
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
facts ["titles.edit",["en","fr","de"],{"permission":"string"}]
added true
`
	if err != nil || string(out) != want {
		t.Errorf("%v\nwant\n%s", err, want)
	}
	_ = api.Public
}
