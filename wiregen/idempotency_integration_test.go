//go:build integration

package wiregen_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

const windowMain = `import { ENDPOINTS } from "./client.gen.ts";
console.log(JSON.stringify(Object.fromEntries(Object.entries(ENDPOINTS).map(([k, v]) => [k, (v as { idempotencyWindowMs?: number }).idempotencyWindowMs ?? null]))));
`

// TestIdempotencyWindowInClient: each Keyed row's descriptor, and so its
// ENDPOINTS entry, carries its window in milliseconds, the published
// window_s times 1000, for a client that resends with the same key; no
// other row carries one.
func TestIdempotencyWindowInClient(t *testing.T) {
	d := derivedTable(t)
	_, out := recordedClient(t, tableRegistry(t, d), windowMain)
	var got map[string]*int64
	if err := json.Unmarshal([]byte(out), &got); err != nil {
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
	if !strings.Contains(out, `"jobs.import":86400000`) {
		t.Errorf("jobs.import's window is not a day in milliseconds: %s", out)
	}
}
