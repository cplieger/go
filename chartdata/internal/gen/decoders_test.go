package gen_test

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/wiregen/v3"
)

// decodeFixtures runs every frame, count and read fixture, and the read-state
// refusal's frame, through the decoders an app's wiregen run writes for
// chartdata's types, and prints per fixture the type of the as_of its read
// carries, "-" for a frame with no read, or "refused".
const decodeFixtures = `import { readdirSync, readFileSync } from "node:fs";
import * as decoders from "./decoders.gen.ts";
const dir = process.argv[2];
const decode = (name: string, body: any): any => {
  const type = body.type ?? "";
  const decoder = name.startsWith("count-") ? "decodeCount"
    : name.startsWith("read-") ? "decodeRead"
    : "decode" + type.charAt(0).toUpperCase() + type.slice(1) + "Frame";
  return (decoders as any)[decoder](body);
};
for (const name of readdirSync(dir).sort()) {
  let body = JSON.parse(readFileSync(dir + "/" + name, "utf8"));
  if (name === "refusal-read-state.json") {
    body = body.frame;
  } else if (!name.startsWith("frame-") && !name.startsWith("count-") && !name.startsWith("read-")) {
    continue;
  }
  try {
    const v = decode(name, body);
    const read = name.startsWith("count-") || name.startsWith("read-") ? v : v.read;
    console.log(name + " " + (read === undefined ? "-" : read.as_of === null ? "null" : typeof read.as_of));
  } catch {
    console.log(name + " refused");
  }
}
`

// resolveTS lets node run the generated modules, which import each other by
// the .js name tsc emits: a missing .js specifier resolves to its .ts file,
// and @cplieger/httpwire, which the validators import for an instant, to
// this repository's own (httpwireSource).
var resolveTS = `import { registerHooks } from "node:module";
registerHooks({
  resolve(specifier, context, nextResolve) {
    try {
      return nextResolve(specifier, context);
    } catch (err) {
      if (err?.code === "ERR_MODULE_NOT_FOUND" && specifier === "@cplieger/httpwire") {
        return nextResolve(` + strconv.Quote(httpwireSource()) + `, context);
      }
      if (err?.code !== "ERR_MODULE_NOT_FOUND" || !specifier.endsWith(".js")) {
        throw err;
      }
      return nextResolve(specifier.slice(0, -3) + ".ts", context);
    }
  },
});
`

// httpwireSource is the file URL of this repository's @cplieger/httpwire
// entry.
func httpwireSource() string {
	abs, err := filepath.Abs(filepath.Join("..", "..", "..", "httpwire", "web", "src", "index.ts"))
	if err != nil {
		panic(err)
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

// TestDecodersReadEveryFixture holds the fixtures to the TypeScript an app
// decodes them with: each frame, count and read decodes, a read's as_of
// reaches the page as a string, or null before the first whole read, and a
// state outside the six is refused.
func TestDecodersReadEveryFixture(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is not on PATH: %v", err)
	}
	var r wiregen.Registry
	for _, typ := range chartdata.WireTypes() {
		r.Types = append(r.Types, wiregen.TypeOf(typ))
	}
	for _, typ := range chartdata.WireEnums() {
		r.Enums = append(r.Enums, wiregen.EnumRef{Type: wiregen.TypeOf(typ)})
	}
	for _, u := range chartdata.WireUnions() {
		r.Unions = append(r.Unions, wiregen.Union{Type: wiregen.TypeOf(u.Type), Tag: u.Tag, Cases: u.Cases})
	}
	dir := t.TempDir()
	if err := r.Generate(t.Context(), wiregen.WithTSDir(dir)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for name, body := range map[string]string{"package.json": `{"type": "module"}`, "hooks.mjs": resolveTS, "main.ts": decodeFixtures} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fixtures, err := filepath.Abs(filepath.Join(root, "contract", "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	// Node strips the types of a .ts module natively from 22.6
	// (https://nodejs.org/api/typescript.html#type-stripping).
	cmd := exec.CommandContext(t.Context(), node, "--experimental-strip-types", "--no-warnings", "--import", "./hooks.mjs", "main.ts", fixtures)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	want := []string{
		"count-blind.json string", "count-complete.json string", "count-excluded.json null",
		"count-partial.json string", "count-unread.json null", "count-unsupported.json null",
		"read-blind.json string", "read-complete.json string", "read-excluded.json null",
		"read-partial.json string", "read-unread.json null", "read-unsupported.json null",
	}
	entries, err := os.ReadDir(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case name == "frame-series-read.json":
			want = append(want, name+" string")
		case strings.HasPrefix(name, "frame-"):
			want = append(want, name+" -")
		}
	}
	want = append(want, "refusal-read-state.json refused")
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the decoders read the fixtures as\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
