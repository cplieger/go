//go:build integration

package wiregen_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// replayMain calls every ENDPOINTS entry's request() with one arguments
// object every fixture row accepts, and prints whether the descriptor
// carries the removed idempotencyWindowMs and the spec's replay member,
// "absent" when it has none.
const replayMain = `import { ENDPOINTS } from "./client.gen.ts";
const args = { id: "n1", name: "a.txt", body: {}, ifMatch: "0000000000000000.1" };
const out: Record<string, unknown> = {};
for (const [name, row] of Object.entries(ENDPOINTS)) {
  const spec = (row.request as (a: unknown) => object | undefined)(args);
  out[name] = {
    descriptor: Object.hasOwn(row, "idempotencyWindowMs"),
    replay: spec === undefined ? "refused" : Object.hasOwn(spec, "replay") ? (spec as { replay: unknown }).replay : "absent",
  };
}
console.log(JSON.stringify(out));
`

// TestReplayInSpec: each Keyed row's EndpointSpec carries replay with
// exactly windowMs, httpwire.PolicyOf's window_s times 1000, and no other
// row's carries one (client-contract EndpointSpec: "Present only on a Keyed
// row: its published x-idempotency", the window only). No descriptor keeps
// the window beside its request().
func TestReplayInSpec(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list", "jobs.import", "notes.import"))
	_, out := recordedClient(t, tableRegistry(t, d), replayMain)
	var got map[string]struct {
		Descriptor bool `json:"descriptor"`
		Replay     any  `json:"replay"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	rows := tableRows(d)
	if len(got) != len(rows) {
		t.Errorf("ENDPOINTS has %d entries, the table %d rows", len(got), len(rows))
	}
	keyed := 0
	for _, ep := range rows {
		g, ok := got[ep.Name]
		if !ok {
			t.Errorf("%s: no ENDPOINTS entry", ep.Name)
			continue
		}
		if g.Descriptor {
			t.Errorf("%s: the descriptor carries idempotencyWindowMs", ep.Name)
		}
		p, isKeyed := httpwire.PolicyOf(&ep)
		if !isKeyed {
			if g.Replay != "absent" {
				t.Errorf("%s is not Keyed, but its spec's replay is %v", ep.Name, g.Replay)
			}
			continue
		}
		keyed++
		want := map[string]any{"windowMs": float64(p.WindowS * int64(time.Second/time.Millisecond))}
		if !reflect.DeepEqual(g.Replay, want) {
			t.Errorf("%s: replay = %v, want %v", ep.Name, g.Replay, want)
		}
	}
	if keyed == 0 {
		t.Fatal("the fixture table has no Keyed row")
	}
	if r := got["jobs.import"].Replay; !reflect.DeepEqual(r, map[string]any{"windowMs": float64(86400000)}) {
		t.Errorf("jobs.import's replay = %v, want a day in milliseconds", r)
	}
}
