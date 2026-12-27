//go:build integration

package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The client of a table whose adapters admit every row has no call of its
// own; it compiles under the strict tsconfig, noUnusedLocals included, and
// gives an adapter's client the version to send.
func TestAClientWithNoCallOfItsOwnCompiles(t *testing.T) {
	r := doorRegistry(t, derivedTable(t, onlyTheDoor))
	version := httpwire.WireVersion([]byte(mustGen(t, r.openapiFile)))
	main := `import { ENDPOINTS, WIRE_VERSION } from "./client.gen.js";
console.log(WIRE_VERSION, Object.keys(ENDPOINTS).length);
`
	if out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main}); strings.TrimSpace(out) != version+" 0" {
		t.Errorf("node output %q, want %s and no endpoint", out, version)
	}
}
