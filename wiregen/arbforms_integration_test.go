//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
)

// arbformsMain prints a seeded batch of each request arbitrary, of Shared's
// answer arbitrary, and the number of answer draws (Shared, Node, Item) the
// generated decoders took, which throw on a value they refuse.
const arbformsMain = `import * as fc from "fast-check";
import { arbChain, arbChecked, arbCreate, arbEventBatch, arbForest, arbGrove, arbItem, arbNode, arbNoteBatch, arbOrder, arbReading, arbShared, arbTally } from "./arbitraries.gen.js";
import { decodeItem, decodeNode, decodeShared } from "./decoders.gen.js";
const draw = async <T>(arb: fc.Arbitrary<T>): Promise<T[]> => await fc.sample(arb, { numRuns: 80, seed: 7 });
const shared = await draw(arbShared);
const decoded = [...shared.map(decodeShared), ...(await draw(arbNode)).map(decodeNode), ...(await draw(arbItem)).map(decodeItem)].length;
console.log(JSON.stringify({ create: await draw(arbCreate), chain: await draw(arbChain), checked: await draw(arbChecked), forest: await draw(arbForest), events: await draw(arbEventBatch), grove: await draw(arbGrove), order: await draw(arbOrder), notes: await draw(arbNoteBatch), readings: await draw(arbReading), tallies: await draw(arbTally), shared, decoded }));
`

// arbformsBindings binds each arbforms row: chains.send answers the chain's
// head, events.send a note, the others a fixed value.
func arbformsBindings() []httpwire.Binding {
	item := arbforms.Item{Name: "n"}
	return []httpwire.Binding{
		httpwire.Bind("items.send", func(context.Context, httpwire.Call[none, none, arbforms.Create, none]) (arbforms.Item, error) {
			return item, nil
		}),
		stub[none, none, none, arbforms.Shared]("items.shared"),
		httpwire.Bind("chains.send", func(_ context.Context, c httpwire.Call[none, none, arbforms.Chain, none]) (arbforms.Node, error) {
			return c.Body.Head, nil
		}),
		httpwire.Bind("checks.send", func(context.Context, httpwire.Call[none, none, arbforms.Checked, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("forests.send", func(context.Context, httpwire.Call[none, none, arbforms.Forest, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("events.send", func(context.Context, httpwire.Call[none, none, arbforms.EventBatch, none]) (arbforms.Event, error) {
			return arbforms.Event{Kind: "note"}, nil
		}),
		httpwire.Bind("groves.send", func(context.Context, httpwire.Call[none, none, arbforms.Grove, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("orders.send", func(context.Context, httpwire.Call[none, none, arbforms.Order, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("notes.send", func(context.Context, httpwire.Call[none, none, arbforms.NoteBatch, none]) (arbforms.Note, error) {
			return arbforms.Note{}, nil
		}),
		httpwire.Bind("readings.send", func(context.Context, httpwire.Call[none, none, arbforms.Reading, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("tallies.send", func(context.Context, httpwire.Call[none, none, arbforms.Tally, none]) (arbforms.Item, error) {
			return item, nil
		}),
	}
}

// rfc3339 is the text toISOString writes, which Go's time.Time reads.
var rfc3339 = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// TestArbitrariesDrawWhatTheBinderTakes: under the real fast-check, the
// generated arbitraries type-check; an answer type's draws pass its
// decoder; and each request type's draws reach the presence and null states
// its request form allows, and httpwire's binder takes every one: a
// request-only body holding a type both directions carry, a recursive
// request form reached through a request-only wrapper, a request union, a
// request union one case of which holds a counted list of itself, a union
// both directions carry reached through a request-only wrapper, and a
// struct whose capped draw holds a counted list. The binder holds every
// drawn list to its Count at every depth a draw reaches;
// TestGenerateArbitraries_CappedCountHoldsItsLeastItems pins the capped list
// itself.
func TestArbitrariesDrawWhatTheBinderTakes(t *testing.T) {
	r := arbformsReg(t)
	api := startAPI(t, arbforms.Table(), arbformsBindings(), []byte(mustGen(t, r.openapiFile)))
	dir := httpwireProject(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": arbformsMain})
	linkFastCheck(t, dir)
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", append(slices.Clone(nodeArgs), "main.ts")...)
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var drawn struct {
		Create   []map[string]any `json:"create"`
		Chain    []map[string]any `json:"chain"`
		Checked  []map[string]any `json:"checked"`
		Forest   []map[string]any `json:"forest"`
		Events   []map[string]any `json:"events"`
		Grove    []map[string]any `json:"grove"`
		Order    []map[string]any `json:"order"`
		Notes    []map[string]any `json:"notes"`
		Readings []map[string]any `json:"readings"`
		Tallies  []map[string]any `json:"tallies"`
		Shared   []map[string]any `json:"shared"`
		Decoded  int              `json:"decoded"`
	}
	if err := json.Unmarshal([]byte(out), &drawn); err != nil {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	if drawn.Decoded != 240 {
		t.Errorf("the decoders took %d of 240 answer draws", drawn.Decoded)
	}
	for _, batch := range []struct {
		path  string
		draws []map[string]any
	}{{"/api/items/send", drawn.Create}, {"/api/chains/send", drawn.Chain}, {"/api/checks/send", drawn.Checked}, {"/api/forests/send", drawn.Forest}, {"/api/events/send", drawn.Events}, {"/api/groves/send", drawn.Grove}, {"/api/orders/send", drawn.Order}, {"/api/notes/send", drawn.Notes}, {"/api/readings/send", drawn.Readings}, {"/api/tallies/send", drawn.Tallies}} {
		if len(batch.draws) != 80 {
			t.Fatalf("%s: %d draws, want 80", batch.path, len(batch.draws))
		}
		for _, v := range batch.draws {
			body, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if w := send(t, api, http.MethodPost, batch.path, string(body)); w.Code != http.StatusOK {
				t.Errorf("%s: the binder answered %d %s to the draw %s", batch.path, w.Code, w.Body, body)
			}
		}
	}
	seen := map[string]bool{}
	for _, v := range drawn.Create {
		item, hasItem := v["item"]
		seen["item absent"] = seen["item absent"] || !hasItem
		seen["item present"] = seen["item present"] || hasItem && item != nil
		seen["labels null"] = seen["labels null"] || v["labels"] == nil
		seen["labels map"] = seen["labels map"] || v["labels"] != nil
		tags, hasTags := v["tags"]
		seen["tags absent"] = seen["tags absent"] || !hasTags
		seen["tags null"] = seen["tags null"] || hasTags && tags == nil
		seen["tags listed"] = seen["tags listed"] || len(asSlice(tags)) > 0
		hint, hasHint := v["shared"].(map[string]any)["hint"]
		seen["shared hint absent"] = seen["shared hint absent"] || !hasHint
		seen["shared hint sent"] = seen["shared hint sent"] || hasHint && hint != nil
		if at, _ := v["at"].(string); !rfc3339.MatchString(at) {
			t.Errorf("create's at = %q, want RFC 3339 text", v["at"])
		}
	}
	for _, v := range drawn.Shared {
		seen["answer hint null"] = seen["answer hint null"] || v["hint"] == nil
		seen["answer hint text"] = seen["answer hint text"] || v["hint"] != nil
	}
	for _, v := range drawn.Chain {
		depth := 0
		for n, ok := v["head"].(map[string]any); ok; n, ok = n["next"].(map[string]any) {
			depth++
		}
		seen["one node"] = seen["one node"] || depth == 1
		seen["a chain of three"] = seen["a chain of three"] || depth >= 3
	}
	for _, v := range drawn.Checked {
		stored, has := v["stored"]
		seen[v["state"].(string)+" stored"] = seen[v["state"].(string)+" stored"] || has && stored != nil
		seen[v["state"].(string)+" no stored"] = seen[v["state"].(string)+" no stored"] || !has
	}
	for _, v := range drawn.Forest {
		seen[v["kind"].(string)] = true
		for _, tree := range asSlice(v["trees"]) {
			seen["grove in grove"] = seen["grove in grove"] || tree.(map[string]any)["kind"] == "grove"
		}
	}
	for _, batch := range drawn.Events {
		for _, e := range asSlice(batch["events"]) {
			ev := e.(map[string]any)
			if ev["kind"] != "hint" {
				seen["note event"] = true
				continue
			}
			_, hasHint := ev["shared"].(map[string]any)["hint"]
			seen["hint event without its hint"] = seen["hint event without its hint"] || !hasHint
			seen["hint event with its hint"] = seen["hint event with its hint"] || hasHint
		}
	}
	for _, v := range drawn.Grove {
		seen["groves three deep"] = seen["groves three deep"] || groveDepth(v) >= 3
	}
	for _, want := range []string{
		"item absent", "item present", "labels null", "labels map", "tags absent", "tags null", "tags listed",
		"shared hint absent", "shared hint sent", "answer hint null", "answer hint text", "one node", "a chain of three",
		"gone stored", "unchanged stored", "unchanged no stored", "grove", "leaf", "grove in grove",
		"note event", "hint event without its hint", "hint event with its hint", "groves three deep",
	} {
		if !seen[want] {
			t.Errorf("no draw reached %q", want)
		}
	}
	if seen["gone no stored"] {
		t.Error("a gone draw left out stored, which its case requires")
	}
}

// groveDepth is how many groves deep v, a drawn Grove, nests.
func groveDepth(v map[string]any) int {
	deepest := 0
	for _, kid := range asSlice(v["kids"]) {
		if up, ok := kid.(map[string]any)["up"].(map[string]any); ok {
			deepest = max(deepest, groveDepth(up))
		}
	}
	return 1 + deepest
}

// asSlice is v as a JSON array, nil when it is none.
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
