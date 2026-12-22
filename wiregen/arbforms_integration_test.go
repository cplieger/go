//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
)

// arbformsMain prints a seeded batch of each request arbitrary, of Shared's
// answer arbitrary, and the number of answer draws (Shared, Node, Item,
// Chainlet) the generated decoders took, which throw on a value they
// refuse. Its strict compile also refuses an order case with no payload.
const arbformsMain = `import * as fc from "fast-check";
import { arbChain, arbChainlet, arbChainletBatch, arbChecked, arbCreate, arbEventBatch, arbForest, arbGrove, arbItem, arbNode, arbNoteBatch, arbOrder, arbParcel, arbReading, arbShared, arbTally, arbTight, arbBundle } from "./arbitraries.gen.js";
import { decodeChainlet, decodeItem, decodeNode, decodeShared } from "./decoders.gen.js";
import type { Order } from "./types.gen.js";
// @ts-expect-error a request's order case sends its payload.
export const missingPayload: Order = { kind: "order" };
const draw = async <T>(arb: fc.Arbitrary<T>): Promise<T[]> => await fc.sample(arb, { numRuns: 80, seed: 7 });
const shared = await draw(arbShared);
const decoded = [...shared.map(decodeShared), ...(await draw(arbNode)).map(decodeNode), ...(await draw(arbItem)).map(decodeItem), ...(await draw(arbChainlet)).map(decodeChainlet)].length;
console.log(JSON.stringify({ create: await draw(arbCreate), chain: await draw(arbChain), checked: await draw(arbChecked), forest: await draw(arbForest), events: await draw(arbEventBatch), grove: await draw(arbGrove), order: await draw(arbOrder), notes: await draw(arbNoteBatch), readings: await draw(arbReading), tallies: await draw(arbTally), parcels: await draw(arbParcel), chainlets: await draw(arbChainletBatch), tights: await draw(arbTight), bundles: await draw(arbBundle), shared, decoded }));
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
		httpwire.Bind("tights.send", func(context.Context, httpwire.Call[none, none, arbforms.Tight, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("bundles.send", func(context.Context, httpwire.Call[none, none, arbforms.Bundle, none]) (arbforms.Item, error) {
			return item, nil
		}),
		httpwire.Bind("parcels.send", func(context.Context, httpwire.Call[none, none, arbforms.Parcel, none]) (arbforms.Box, error) {
			return arbforms.Box{}, nil
		}),
		httpwire.Bind("chainlets.send", func(context.Context, httpwire.Call[none, none, arbforms.ChainletBatch, none]) (arbforms.Chainlet, error) {
			return arbforms.Chainlet{Kind: "leaf"}, nil
		}),
	}
}

// rfc3339 is the text toISOString writes, which Go's time.Time reads.
var rfc3339 = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// TestArbitrariesDrawWhatTheBinderTakes: under the real fast-check and a
// strict tsconfig, the generated arbitraries type-check; an answer type's
// draws pass its decoder; each request type's draws reach the presence and
// null states its request form allows; and httpwire's binder takes every
// drawn body as node printed it.
func TestArbitrariesDrawWhatTheBinderTakes(t *testing.T) {
	r := arbformsReg(t)
	// A registered BoxInput beside Box's request entry: two model entries of
	// one key would fail the strict compile.
	r.Types = append(r.Types, wiregen.TypeRef[arbforms.BoxInput]())
	api := startAPI(t, arbforms.Table(), arbformsBindings(), []byte(mustGen(t, r.openapiFile)))
	out := runFastCheck(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": arbformsMain})
	var drawn struct {
		Create    []json.RawMessage `json:"create"`
		Chain     []json.RawMessage `json:"chain"`
		Checked   []json.RawMessage `json:"checked"`
		Forest    []json.RawMessage `json:"forest"`
		Events    []json.RawMessage `json:"events"`
		Grove     []json.RawMessage `json:"grove"`
		Order     []json.RawMessage `json:"order"`
		Notes     []json.RawMessage `json:"notes"`
		Readings  []json.RawMessage `json:"readings"`
		Tallies   []json.RawMessage `json:"tallies"`
		Parcels   []json.RawMessage `json:"parcels"`
		Chainlets []json.RawMessage `json:"chainlets"`
		Tights    []json.RawMessage `json:"tights"`
		Bundles   []json.RawMessage `json:"bundles"`
		Shared    []json.RawMessage `json:"shared"`
		Decoded   int               `json:"decoded"`
	}
	if err := json.Unmarshal([]byte(out), &drawn); err != nil {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	if drawn.Decoded != 320 {
		t.Errorf("the decoders took %d of 320 answer draws", drawn.Decoded)
	}
	for _, batch := range []struct {
		path  string
		draws []json.RawMessage
	}{{"/api/items/send", drawn.Create}, {"/api/chains/send", drawn.Chain}, {"/api/checks/send", drawn.Checked}, {"/api/forests/send", drawn.Forest}, {"/api/events/send", drawn.Events}, {"/api/groves/send", drawn.Grove}, {"/api/orders/send", drawn.Order}, {"/api/notes/send", drawn.Notes}, {"/api/readings/send", drawn.Readings}, {"/api/tallies/send", drawn.Tallies}, {"/api/parcels/send", drawn.Parcels}, {"/api/chainlets/send", drawn.Chainlets}, {"/api/tights/send", drawn.Tights}, {"/api/bundles/send", drawn.Bundles}} {
		if len(batch.draws) != 80 {
			t.Fatalf("%s: %d draws, want 80", batch.path, len(batch.draws))
		}
		for _, body := range batch.draws {
			if w := send(t, api, http.MethodPost, batch.path, string(body)); w.Code != http.StatusOK {
				t.Errorf("%s: the binder answered %d %s to the draw %s", batch.path, w.Code, w.Body, body)
			}
		}
	}
	seen := map[string]bool{}
	for _, v := range objects(t, drawn.Create) {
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
	for _, v := range objects(t, drawn.Shared) {
		seen["answer hint null"] = seen["answer hint null"] || v["hint"] == nil
		seen["answer hint text"] = seen["answer hint text"] || v["hint"] != nil
	}
	for _, v := range objects(t, drawn.Chain) {
		depth := 0
		for n, ok := v["head"].(map[string]any); ok; n, ok = n["next"].(map[string]any) {
			depth++
		}
		seen["one node"] = seen["one node"] || depth == 1
		seen["a chain of three"] = seen["a chain of three"] || depth >= 3
	}
	for _, v := range objects(t, drawn.Checked) {
		stored, has := v["stored"]
		seen[v["state"].(string)+" stored"] = seen[v["state"].(string)+" stored"] || has && stored != nil
		seen[v["state"].(string)+" no stored"] = seen[v["state"].(string)+" no stored"] || !has
	}
	for _, v := range objects(t, drawn.Forest) {
		seen[v["kind"].(string)] = true
		for _, tree := range asSlice(v["trees"]) {
			seen["grove in grove"] = seen["grove in grove"] || tree.(map[string]any)["kind"] == "grove"
		}
	}
	for _, batch := range objects(t, drawn.Events) {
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
	for _, v := range objects(t, drawn.Grove) {
		seen["groves three deep"] = seen["groves three deep"] || groveDepth(v) >= 3
	}
	for _, v := range objects(t, drawn.Order) {
		payload, has := v["payload"]
		seen[v["kind"].(string)] = true
		if v["kind"] == "order" && (!has || payload == nil) {
			t.Errorf("an order draw left out its payload: %v", v)
		}
	}
	for _, batch := range objects(t, drawn.Notes) {
		meta := batch["meta"]
		seen["meta null"] = seen["meta null"] || meta == nil
		seen["meta value"] = seen["meta value"] || meta != nil
		for _, n := range asSlice(batch["notes"]) {
			extra, has := n.(map[string]any)["extra"]
			seen["extra absent"] = seen["extra absent"] || !has
			seen["extra sent"] = seen["extra sent"] || has
			if has && extra == nil {
				t.Errorf("a note draw sent its extra as null: %v", batch)
			}
		}
	}
	for _, v := range objects(t, drawn.Parcels) {
		seen[v["kind"].(string)] = true
		switch c := v["contents"]; v["kind"] {
		case "box":
			label, has := c.(map[string]any)["label"]
			seen["box label absent"] = seen["box label absent"] || !has
			seen["box label sent"] = seen["box label sent"] || has
			if has && label == nil {
				t.Errorf("a box draw sent its label as null: %v", v)
			}
		case "count":
			if _, text := c.(string); !text {
				t.Errorf("a count draw is no quoted number: %v", v)
			}
		case "flag":
			seen["flag null"] = seen["flag null"] || c == nil
			seen["flag bool"] = seen["flag bool"] || c != nil
		case "boxes":
			seen["boxes listed"] = seen["boxes listed"] || len(asSlice(c)) > 0
		}
	}
	for _, v := range objects(t, drawn.Readings) {
		big, _ := v["big"].(string)
		if _, err := strconv.ParseFloat(big, 64); errors.Is(err, strconv.ErrRange) {
			seen["big past doubles"] = true
		}
	}
	for _, v := range objects(t, drawn.Bundles) {
		deep, crate := v["deep"].(map[string]any), v["crate"].(map[string]any)
		_, hasDeep := deep["payload"]
		seen["deep payload absent"] = seen["deep payload absent"] || !hasDeep
		seen["deep payload sent"] = seen["deep payload sent"] || hasDeep
		if crate["kind"] == "stocked" {
			seen["stocked payload null"] = seen["stocked payload null"] || crate["payload"] == nil
			seen["stocked payload map"] = seen["stocked payload map"] || crate["payload"] != nil
		}
	}
	for _, batch := range objects(t, drawn.Chainlets) {
		for _, c := range asSlice(batch["chainlets"]) {
			seen["chainlets three deep"] = seen["chainlets three deep"] || chainletDepth(c.(map[string]any)) >= 3
		}
	}
	for _, v := range objects(t, drawn.Tights) {
		span := v["span"].(string)
		seen["span of 2 bytes"] = seen["span of 2 bytes"] || len(span) == 2
		seen["span of 64 bytes"] = seen["span of 64 bytes"] || len(span) == 64
		seen["span past ASCII"] = seen["span past ASCII"] || len(span) > len([]rune(span))
		if n := len(asSlice(v["glyphs"])); n != 128 {
			t.Errorf("a Tight draw holds %d glyphs, want 128", n)
		}
	}
	for _, want := range []string{
		"item absent", "item present", "labels null", "labels map", "tags absent", "tags null", "tags listed",
		"shared hint absent", "shared hint sent", "answer hint null", "answer hint text", "one node", "a chain of three",
		"gone stored", "unchanged stored", "unchanged no stored", "grove", "leaf", "grove in grove",
		"note event", "hint event without its hint", "hint event with its hint", "groves three deep",
		"none", "order", "meta null", "meta value", "extra absent", "extra sent",
		"box", "count", "flag", "box label absent", "box label sent", "flag null", "flag bool", "chainlets three deep",
		"span of 2 bytes", "span of 64 bytes", "span past ASCII", "boxes", "boxes listed", "big past doubles",
		"deep payload absent", "deep payload sent", "stocked payload null", "stocked payload map",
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

// chainletDepth is how many chainlets deep v, a drawn Chainlet, nests.
func chainletDepth(v map[string]any) int {
	if next, ok := v["next"].(map[string]any); ok {
		return 1 + chainletDepth(next)
	}
	return 1
}

// volumeMain prints, for each of 20 seeded draws of Volume, the steps the
// draw took (its calls of globalThis.String.fromCodePoint, which writes each
// scalar, and of globalThis.BigInt, which counts and ranks texts) and the
// UTF-8 bytes of its texts.
const volumeMain = `import * as fc from "fast-check";
import { arbVolume } from "./arbitraries.gen.js";
const fromCodePoint = globalThis.String.fromCodePoint.bind(globalThis.String);
const bigInt = globalThis.BigInt;
let steps = 0;
globalThis.String.fromCodePoint = (...points: number[]): string => {
  steps++;
  return fromCodePoint(...points);
};
globalThis.BigInt = ((v: bigint | boolean | number | string): bigint => {
  steps++;
  return bigInt(v);
}) as unknown as BigIntConstructor;
const bytes = (s: string): number => new globalThis.TextEncoder().encode(s).length;
const draws: { steps: number; folio: number; scroll: number; leaves: number[]; distinct: number }[] = [];
for (let seed = 1; seed <= 20; seed++) {
  steps = 0;
  for (const v of await fc.sample(arbVolume, { numRuns: 1, seed })) {
    draws.push({ steps, folio: bytes(v.folio), scroll: bytes(v.scroll), leaves: v.leaves.map(bytes), distinct: new globalThis.Set(v.leaves).size });
  }
}
console.log(JSON.stringify(draws));
`

// TestArbitrariesDrawLargeBoundsInFewSteps: a draw's cost does not grow with
// its byte bounds. Each draw of Volume, whose texts take 2^20 bytes or up to
// 2^20 and whose set takes twelve 4096-byte members, some from the ranks,
// takes at most 1000 steps, far fewer than one per byte, and is in bounds.
func TestArbitrariesDrawLargeBoundsInFewSteps(t *testing.T) {
	r := newTestRegistry(wiregen.WithArbitraries(true))
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Volume]()}
	out := runFastCheck(t, r, map[string]string{"main.ts": volumeMain})
	var draws []struct {
		Steps    int   `json:"steps"`
		Folio    int   `json:"folio"`
		Scroll   int   `json:"scroll"`
		Leaves   []int `json:"leaves"`
		Distinct int   `json:"distinct"`
	}
	if err := json.Unmarshal([]byte(out), &draws); err != nil || len(draws) != 20 {
		t.Fatalf("node output (%d draws): %v\n%.2000s", len(draws), err, out)
	}
	top := false
	for i, d := range draws {
		if d.Steps > 1000 {
			t.Errorf("draw %d took %d steps, want at most 1000", i, d.Steps)
		}
		if d.Folio != 1<<20 || d.Scroll > 1<<20 {
			t.Errorf("draw %d: a folio of %d bytes and a scroll of %d, want 2^20 and at most 2^20", i, d.Folio, d.Scroll)
		}
		if len(d.Leaves) != 12 || d.Distinct != 12 || slices.ContainsFunc(d.Leaves, func(n int) bool { return n != 4096 }) {
			t.Errorf("draw %d: leaves of %v bytes, %d distinct, want twelve distinct of 4096", i, d.Leaves, d.Distinct)
		}
		top = top || d.Scroll == 1<<20
	}
	if !top {
		t.Error("no draw put a scroll at its top, 2^20 bytes")
	}
}

// picksMain prints 5000 seeded draws of Picks.
const picksMain = `import * as fc from "fast-check";
import { arbPicks } from "./arbitraries.gen.js";
console.log(JSON.stringify(await fc.sample(arbPicks, { numRuns: 5000, seed: 7 })));
`

// TestArbitrariesSetsReachTheirWholeDomain: a set's draws are distinct,
// within its Count and Bytes, and not held to the lowest values of its
// element's order: Initials, one or two Letters, draws each of the 128
// Letters alone, U+007F among them, and Phrases, Spans of 2 to 64 bytes,
// draws a member past 8 bytes.
func TestArbitrariesSetsReachTheirWholeDomain(t *testing.T) {
	r := newTestRegistry(wiregen.WithArbitraries(true))
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Picks]()}
	out := runFastCheck(t, r, map[string]string{"main.ts": picksMain})
	var draws []struct {
		Initials []string `json:"initials"`
		Phrases  []string `json:"phrases"`
	}
	if err := json.Unmarshal([]byte(out), &draws); err != nil || len(draws) != 5000 {
		t.Fatalf("node output (%d draws): %v\n%.2000s", len(draws), err, out)
	}
	alone, long := map[string]bool{}, false
	for _, d := range draws {
		if !setWithin(d.Initials, 1, 2, 1, 1) || !setWithin(d.Phrases, 1, 3, 2, 64) {
			t.Errorf("a draw is not distinct or passes its Count or Bytes: %+q", d)
		}
		if len(d.Initials) == 1 {
			alone[d.Initials[0]] = true
		}
		long = long || slices.ContainsFunc(d.Phrases, func(s string) bool { return len(s) > 8 })
	}
	if len(alone) != 128 {
		t.Errorf("Initials drew %d of the 128 Letters alone, want every one", len(alone))
	}
	if !long {
		t.Error("no draw of Phrases holds a member past 8 bytes")
	}
}

// setWithin reports whether items are distinct, lo to hi of them, each of
// least to most UTF-8 bytes.
func setWithin(items []string, lo, hi, least, most int) bool {
	if len(items) < lo || len(items) > hi {
		return false
	}
	seen := map[string]bool{}
	for _, s := range items {
		if seen[s] || len(s) < least || len(s) > most {
			return false
		}
		seen[s] = true
	}
	return true
}

// TestArbitrariesHelpersCompileAlone: under the strict tsconfig, the module
// declares each helper its draws call and no other, for a registry drawing
// only a bounded text, only a set of any strings, no helper, or a union whose
// one bounded text is the tag each case fixes.
func TestArbitrariesHelpersCompileAlone(t *testing.T) {
	reg := func(typ wiregen.Type) *testRegistry {
		r := newTestRegistry(wiregen.WithArbitraries(true))
		r.Types = []wiregen.Type{typ}
		return r
	}
	labeled := reg(wiregen.TypeRef[arbforms.Labeled]())
	labeled.Unions = []wiregen.Union{{Type: wiregen.TypeRef[arbforms.Labeled](), Tag: "kind", Cases: map[string][]string{"a": nil, "b": nil}}}
	for name, r := range map[string]*testRegistry{
		"a bounded text":       reg(wiregen.TypeRef[arbforms.Spelled]()),
		"a set of any strings": reg(wiregen.TypeRef[arbforms.Tagged]()),
		"no helper":            reg(wiregen.TypeRef[arbforms.Box]()),
		"a fixed tag":          labeled,
	} {
		t.Run(name, func(t *testing.T) {
			dir := tsProject(t, r, map[string]string{})
			linkFastCheck(t, dir)
			if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
				t.Fatalf("tsc: %v\n%s", err, out)
			}
		})
	}
}

// runFastCheck type-checks r's generated files beside files (main.ts
// among them) against the installed packages, fast-check among them, and
// runs main.ts under node, returning its output.
func runFastCheck(t *testing.T, r *testRegistry, files map[string]string) string {
	t.Helper()
	dir := httpwireProject(t, r, files)
	linkFastCheck(t, dir)
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", append(slices.Clone(nodeArgs), "main.ts")...)
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}

// objects decodes each drawn body as a JSON object.
func objects(t *testing.T, bodies []json.RawMessage) []map[string]any {
	t.Helper()
	out := make([]map[string]any, len(bodies))
	for i, b := range bodies {
		if err := json.Unmarshal(b, &out[i]); err != nil {
			t.Fatalf("draw %s: %v", b, err)
		}
	}
	return out
}

// asSlice is v as a JSON array, nil when it is none.
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
