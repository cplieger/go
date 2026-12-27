//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/openlist"
)

const openListMain = `import * as fc from "fast-check";
import { arbRun, arbSave } from "./arbitraries.gen.js";
import { decodeRun } from "./decoders.gen.js";
const draw = async <T>(arb: fc.Arbitrary<T>): Promise<T[]> => await fc.sample(arb, { numRuns: 80, seed: 7 });
console.log(JSON.stringify({ saves: await draw(arbSave), runs: (await draw(arbRun)).map(decodeRun) }));
`

// The arbitraries of an open list compile, an answer's meet a value that the
// list lacks, alone and in a set, and the binder takes every request drawn, a
// type that an answer carries too included.
func TestArbitrariesOfAnOpenList(t *testing.T) {
	r := openListRegistryOf(t, reflect.TypeFor[openlist.Save]())
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	api := startAPI(t, r.Table, []httpwire.Binding{
		httpwire.Bind("docs.put", func(_ context.Context, c httpwire.Call[none, openlist.Asked, openlist.Save, none]) (openlist.Run, error) {
			return c.Body.Run, nil
		}),
	}, []byte(mustGen(t, r.openapiFile)))
	var drawn struct {
		Saves []json.RawMessage `json:"saves"`
		Runs  []openlist.Run    `json:"runs"`
	}
	out := runFastCheck(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": openListMain})
	if err := json.Unmarshal([]byte(out), &drawn); err != nil {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	for _, body := range drawn.Saves {
		if w := send(t, api, http.MethodPost, "/api/docs/put", string(body)); w.Code != http.StatusOK {
			t.Errorf("the binder answered %d %s to the draw %s", w.Code, w.Body, body)
		}
	}
	listed := map[openlist.Why]bool{openlist.WhyStopped: true, openlist.WhyFailed: true}
	alone, inSet := false, false
	for i := range drawn.Runs {
		alone = alone || !listed[drawn.Runs[i].Why]
		for _, w := range drawn.Runs[i].Known {
			inSet = inSet || !listed[w]
		}
	}
	if len(drawn.Saves) != 80 || len(drawn.Runs) != 80 || !alone || !inSet {
		t.Errorf("%d requests and %d answers drawn, a value the list lacks alone: %v, in a set: %v; want 80, 80 and both", len(drawn.Saves), len(drawn.Runs), alone, inSet)
	}
}
