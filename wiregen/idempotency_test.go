package wiregen_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
)

// The expected values here come from httpwire.PolicyOf, the policy New
// holds a Keyed operation's x-idempotency to, and httpwire's docs/wire.md,
// which fixes the scope as "credential,operation".

func TestIdempotencyPolicy(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	keyed := 0
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			got, has := operationOf(doc, &ep)["x-idempotency"]
			p, ok := httpwire.PolicyOf(&ep)
			if !ok {
				if has {
					t.Errorf("a row that is not Keyed carries x-idempotency %v", got)
				}
				return
			}
			keyed++
			if jsonOf(t, got) != jsonOf(t, decodeJSON(t, jsonOf(t, p))) {
				t.Errorf("x-idempotency = %s, want PolicyOf's %s", jsonOf(t, got), jsonOf(t, p))
			}
			if scope := obj(got)["scope"]; scope != "credential,operation" {
				t.Errorf("scope = %v, want credential,operation", scope)
			}
		})
	}
	t.Run("the fixture's windows and bounds", func(t *testing.T) {
		for name, want := range map[string]map[string]any{
			"jobs.start":   {"window_s": float64(600)},
			"jobs.import":  {"window_s": float64(86400), "max_kept": float64(1000)},
			"notes.import": {"window_s": float64(600), "result": "notes.list"},
		} {
			p := obj(operationOf(doc, rowNamed(t, d, name))["x-idempotency"])
			for k, v := range want {
				if p[k] != v {
					t.Errorf("%s x-idempotency[%s] = %v, want %v", name, k, p[k], v)
				}
			}
		}
		if keyed != 3 {
			t.Errorf("%d Keyed rows carry a policy, want 3", keyed)
		}
	})
}

func decodeJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

const windowMain = `import { ENDPOINTS } from "./client.gen.ts";
console.log(JSON.stringify(Object.fromEntries(Object.entries(ENDPOINTS).map(([k, v]) => [k, (v as { idempotencyWindowMs?: number }).idempotencyWindowMs ?? null]))));
`

// TestIdempotencyWindowInClient: each Keyed row's descriptor, and so its
// ENDPOINTS entry, carries its window in milliseconds, the published
// window_s times 1000, for a client that resends with the same key; no
// other row carries one.
func TestIdempotencyWindowInClient(t *testing.T) {
	headers, err := os.ReadFile(filepath.Join("..", "httpwire", "web", "src", "headers.ts"))
	if err != nil {
		t.Fatal(err)
	}
	transport, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	d := derivedTable(t)
	r := tableRegistry(t, d)
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.ts"))
	dir := nodeModules(t, t.Context(), r, map[string]string{
		"api-client.ts":       string(transport),
		"decoders.gen.js":     "export * from \"./decoders.gen.ts\";\n",
		"httpwire-headers.ts": string(headers),
		"hooks.mjs":           httpwireHooks,
		"main.ts":             windowMain,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./hooks.mjs", "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]*int64
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	for _, ep := range tableRows(d) {
		p, ok := httpwire.PolicyOf(&ep)
		switch w := got[ep.Name]; {
		case !ok && w != nil:
			t.Errorf("%s is not Keyed, but carries idempotencyWindowMs %d", ep.Name, *w)
		case ok && (w == nil || *w != p.WindowS*int64(time.Second/time.Millisecond)):
			t.Errorf("%s idempotencyWindowMs = %v, want %d", ep.Name, w, p.WindowS*1000)
		}
	}
	if !strings.Contains(string(out), `"jobs.import":86400000`) {
		t.Errorf("jobs.import's window is not a day in milliseconds: %s", out)
	}
}
