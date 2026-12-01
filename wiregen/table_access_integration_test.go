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

const keyedMain = `import { recorded, respondWith } from "./api-client.ts";
import { jobsStart, notesSave } from "./client.gen.ts";
respondWith(() => ({ status: 202, body: { id: "j1" } }));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: 'k"1', body: { kind: "x" } })));
console.log(JSON.stringify(recorded.at(-1)?.headers));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: "", body: { kind: "x" } })));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: "\u00e9", body: { kind: "x" } })));
console.log(recorded.length);
respondWith(() => ({ status: 200, body: { id: "n1", text: "t", tag: "0123456789abcdef.8" } }));
console.log((await notesSave({ id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.7" })).ok);
console.log(JSON.stringify(recorded.at(-1)?.headers));
console.log(JSON.stringify(await notesSave({ id: "n1", body: { text: "t" }, ifMatch: "W/x" })));
console.log(recorded.length);
`

func TestKeyedRowTakesRawKey(t *testing.T) {
	t.Run("the formatters", func(t *testing.T) {
		_, out := recordedClient(t, tableRegistry(t, derivedTable(t)), keyedMain)
		invalid := `{"ok":false,"failure":"invalid","status":0}`
		want := []string{
			`{"ok":true,"status":202,"data":{"id":"j1"},"headers":{}}`,
			`{"Idempotency-Key":"\"k\\\"1\""}`,
			invalid, invalid, "1",
			"true",
			`{"If-Match":"\"0123456789abcdef.7\""}`,
			invalid, "2",
		}
		if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("node output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("the arguments", func(t *testing.T) {
		client := mustGen(t, tableRegistry(t, derivedTable(t)).clientFile)
		for _, s := range []string{
			"import { idempotencyKeyHeader, ifMatchHeader } from \"@cplieger/httpwire\";\n",
			"  readonly idempotencyKey: string;\n",
			"  readonly ifMatch: string;\n",
			"idempotencyKeyHeader(args.idempotencyKey)",
			"ifMatchHeader(args.ifMatch)",
		} {
			if !strings.Contains(client, s) {
				t.Errorf("the client holds no %q", s)
			}
		}
	})
	t.Run("no Keyed or IfMatch row", func(t *testing.T) {
		d := derivedTable(t, noFormatterRows)
		if client := mustGen(t, tableRegistry(t, d).clientFile); strings.Contains(client, "@cplieger/httpwire") {
			t.Errorf("the client imports @cplieger/httpwire with no row using it:\n%s", client)
		}
	})
}
