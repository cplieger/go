package wiregen_test

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// newArbRegistry is the arbitraries emitter's fixture: every field shape the
// emitter routes on (enum, bytes, time, raw, interface, slice, map, embedded
// struct), the three recursion shapes (mutual cycle,
// self slice, self map) and a discriminated union.
func newArbRegistry() *testRegistry {
	r := newTestRegistry()
	r.Types = []wiregen.Type{
		wiregen.TypeRef[basic.Address](),
		wiregen.TypeRef[basic.User](),
		wiregen.TypeRef[basic.HasBytes](),
		wiregen.TypeRef[basic.HasTime](),
		wiregen.TypeRef[basic.HasRaw](),
		wiregen.TypeRef[basic.HasMap](),
		wiregen.TypeRef[basic.HasJSONString](),
		wiregen.TypeRef[basic.WithEmbedding](),
		wiregen.TypeRef[edges.CycleA](),
		wiregen.TypeRef[edges.CycleB](),
		wiregen.TypeRef[edges.SelfSlice](),
		wiregen.TypeRef[edges.SelfSliceRequired](),
		wiregen.TypeRef[edges.SelfMap](),
		wiregen.TypeRef[edges.SelfMapRequired](),
		wiregen.TypeRef[edges.MapOfStructs](),
		wiregen.TypeRef[edges.MapVal](),
		wiregen.TypeRef[unions.Holder](),
	}
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[basic.Status](), wiregen.StringEnum[basic.Priority](), wiregen.StringEnum[unions.Kind]()}
	r.Unions = []wiregen.Union{timingUnion(), shapeUnion()}
	return r
}

// TestGenerateArbitraries_DeterministicAcrossRuns holds the emitter to the
// contract determinism_test.go states for every other emitter: byte-identical
// run to run, and independent of registration and map iteration order.
func TestGenerateArbitraries_DeterministicAcrossRuns(t *testing.T) {
	baseline := mustGen(t, newArbRegistry().arbitrariesFile)
	for i := range 5 {
		if got := mustGen(t, newArbRegistry().arbitrariesFile); got != baseline {
			t.Fatalf("GenerateArbitraries is not deterministic (iteration %d)", i)
		}
	}
	shuffled := newArbRegistry()
	slices.Reverse(shuffled.Types)
	if got := mustGen(t, shuffled.arbitrariesFile); got != baseline {
		t.Error("GenerateArbitraries output depends on type registration order")
	}
}

// TestGolden_Arbitraries pins the whole emitted artifact: the shape of a
// generated file IS its contract, so a change to it is a reviewable diff.
func TestGolden_Arbitraries(t *testing.T) {
	pinGoldenTarget(t)
	got := mustGen(t, newArbRegistry().arbitrariesFile)
	goldenCompare(t, "testdata/golden/arbitraries.gen.ts", got)
}

// arbitraryTableKeys returns the keys of the emitted ARBITRARY_BY_TYPE table.
func arbitraryTableKeys(t *testing.T, out string) []string {
	t.Helper()
	const marker = "export const ARBITRARY_BY_TYPE: globalThis.Record<string, fc.Arbitrary<unknown>> = {"
	_, body, found := strings.Cut(out, marker)
	if !found {
		t.Fatalf("no ARBITRARY_BY_TYPE table in output:\n%s", out)
	}
	if head, _, ok := strings.Cut(body, "};"); ok {
		body = head
	}
	keys := regexp.MustCompile(`(?m)^\s{2}(\w+|"(?:[^"\\]|\\.)*"):`).FindAllStringSubmatch(body, -1)
	out2 := make([]string, 0, len(keys))
	for _, k := range keys {
		key := k[1]
		if unquoted, err := strconv.Unquote(key); err == nil {
			key = unquoted
		}
		out2 = append(out2, key)
	}
	return out2
}

// TestGolden_RequestEntryArbitraries pins a model with a private request
// entry: Box's, which a request reaches only through Parcel's raw contents,
// is tied and typed but exported and listed nowhere.
func TestGolden_RequestEntryArbitraries(t *testing.T) {
	pinGoldenTarget(t)
	r := newEndpointRegistry(t, httpwire.Endpoint{Name: "parcels.send", Method: "POST", Path: "/api/parcels/send", Request: typ[arbforms.Parcel](), Response: typ[arbforms.Box]()})
	r.Types = nil
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[arbforms.Parcel](), Tag: "kind",
		Cases: map[string][]string{"box": {"contents"}, "boxes": {"contents"}, "count": {"contents"}, "flag": {"contents"}},
	}}
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	got := mustGen(t, r.arbitrariesFile)
	goldenCompare(t, "testdata/golden/request-entry.arbitraries.gen.ts", got)
	if keys := arbitraryTableKeys(t, got); !slices.Contains(keys, "Box") || !slices.Contains(keys, "Parcel") || slices.Contains(keys, "Box.request") {
		t.Errorf("ARBITRARY_BY_TYPE keys = %v, want Box and Parcel and no request entry", keys)
	}
}

// TestGenerateArbitraries_TableIsTotalOverTheRegistry is the invariant the whole
// reshape exists for: the table is derived from the registry, so it can neither
// miss a registered type nor carry one the registry dropped. The registry is the
// oracle, in both directions.
func TestGenerateArbitraries_TableIsTotalOverTheRegistry(t *testing.T) {
	r := newArbRegistry()
	got := arbitraryTableKeys(t, mustGen(t, r.arbitrariesFile))

	want := make([]string, 0, len(r.Types)+len(r.Enums))
	for _, wt := range r.Types {
		want = append(want, wt.Name)
	}
	for _, ref := range r.Enums {
		want = append(want, ref.Type.Name)
	}
	for _, u := range r.Unions {
		want = append(want, u.Type.Name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("ARBITRARY_BY_TYPE keys = %v, want %v", got, want)
	}
}

// TestGenerateArbitraries_EnumDrawsOnlyDeclaredMembers: the generated enum
// arbitrary is the declared constant set and nothing else, so a value the
// decoder's reqOneOf would reject can never be drawn.
func TestGenerateArbitraries_EnumDrawsOnlyDeclaredMembers(t *testing.T) {
	out := mustGen(t, newArbRegistry().arbitrariesFile)
	for _, want := range []string{
		`export const arbStatus: fc.Arbitrary<Status> = fc.constantFrom("active", "inactive", "banned");`,
		`export const arbPriority: fc.Arbitrary<Priority> = fc.constantFrom("low", "medium", "high", "critical");`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing enum arbitrary %s\ngot:\n%s", want, out)
		}
	}
}

// TestGenerateArbitraries_RecursiveTypesAreTied: a mutual cycle and a self
// reference are emitted through fc.letrec's tie, never as a forward reference to
// a const declared later — which would be a temporal-dead-zone ReferenceError at
// module evaluation, not a type error any consumer's typecheck would catch.
func TestGenerateArbitraries_RecursiveTypesAreTied(t *testing.T) {
	out := mustGen(t, newArbRegistry().arbitrariesFile)
	for _, want := range []string{
		`tie("CycleB")`,
		`tie("CycleA")`,
		`tie("SelfSlice")`,
		`tie("SelfMap")`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("recursive reference %s not tied through fc.letrec; output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "export const arbCycleA: fc.Arbitrary<CycleA> = fc.record") {
		t.Error("CycleA emitted as a standalone const: a forward reference to arbCycleB is a TDZ ReferenceError")
	}
}

// letrecEntry returns one type's arbitrary expression from the emitted
// fc.letrec builder: the text after `  Name: ` up to the next two-space-indented
// key or the builder's close.
func letrecEntry(t *testing.T, out, name string) string {
	t.Helper()
	_, builder, found := strings.Cut(out, "}>((tie) => ({")
	if !found {
		t.Fatalf("no fc.letrec builder in output:\n%s", out)
	}
	_, body, found := strings.Cut(builder, "\n  "+name+": ")
	if !found {
		t.Fatalf("no letrec entry for %s in output:\n%s", name, out)
	}
	end := regexp.MustCompile(`\n  (\w+|"[^"]+"): |\n}\)\);`).FindStringIndex(body)
	if end == nil {
		t.Fatalf("letrec entry for %s has no end", name)
	}
	return body[:end[0]]
}

// TestGenerateArbitraries_RecursionIsHardBounded: a depthIdentifier only BIASES
// fast-check toward shallow values, so a recursive type's generator terminated
// only probabilistically and a deep draw overflowed the stack. Every type that
// can reach itself is a depth-capped fc.oneof whose FIRST branch, the one forced
// at the cap, holds no recursive reference: a recursive collection is empty and
// a recursive optional field is absent.
func TestGenerateArbitraries_RecursionIsHardBounded(t *testing.T) {
	out := mustGen(t, newArbRegistry().arbitrariesFile)
	const capped = "fc.oneof(\n    { maxDepth: "
	cases := []struct {
		name string
		ties []string
	}{
		{name: "SelfSlice", ties: []string{`tie("SelfSlice")`}},
		{name: "SelfSliceRequired", ties: []string{`tie("SelfSliceRequired")`}},
		{name: "SelfMap", ties: []string{`tie("SelfMap")`}},
		{name: "SelfMapRequired", ties: []string{`tie("SelfMapRequired")`}},
		{name: "CycleA", ties: []string{`tie("CycleB")`}},
		{name: "CycleB", ties: []string{`tie("CycleA")`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := letrecEntry(t, out, tc.name)
			if !strings.HasPrefix(entry, capped) {
				t.Fatalf("%s arbitrary is not a depth-capped oneof; got:\n%s", tc.name, entry)
			}
			branches := strings.Split(entry, "\n    fc.record(")
			if len(branches) != 3 {
				t.Fatalf("%s oneof has %d record branches, want 2 (leaf, full); got:\n%s", tc.name, len(branches)-1, entry)
			}
			leaf, full := branches[1], branches[2]
			for _, tie := range tc.ties {
				if strings.Contains(leaf, tie) {
					t.Errorf("%s leaf branch still recurses through %s; leaf:\n%s", tc.name, tie, leaf)
				}
				if !strings.Contains(full, tie) {
					t.Errorf("%s full branch lost %s; full:\n%s", tc.name, tie, full)
				}
			}
		})
	}
	for name, want := range map[string]string{
		"SelfSliceRequired": "children: fc.constant<SelfSliceRequired[]>([])",
		"SelfMapRequired":   "children: fc.constant<{ [key: string]: SelfMapRequired }>({})",
	} {
		if leaf := letrecEntry(t, out, name); !strings.Contains(leaf, want) {
			t.Errorf("%s: a REQUIRED recursive collection must stay present and empty in the leaf (want %q); got:\n%s", name, want, leaf)
		}
	}
	for _, name := range []string{"Address", "User", "MapOfStructs"} {
		if entry := letrecEntry(t, out, name); strings.HasPrefix(entry, "fc.oneof(") {
			t.Errorf("non-recursive %s was wrapped in a depth cap; got:\n%s", name, entry)
		}
	}
}

// TestGenerateArbitraries_NestedCollections: every nested level carries the
// shared size bound.
func TestGenerateArbitraries_NestedCollections(t *testing.T) {
	const (
		arr  = `{ maxLength: 2, size: "small", depthIdentifier: "wiregen" }`
		dict = `{ maxKeys: 2, size: "small", depthIdentifier: "wiregen" }`
	)
	lo, hi := int64(math.MinInt32), int64(math.MaxInt32)
	cases := []struct {
		typ  wiregen.Type
		name string
		want string
	}{
		{
			name: "SliceOfSlice",
			typ:  wiregen.TypeRef[edges.SliceOfSlice](),
			want: "matrix: fc.array(fc.array(fc.string({ unit: \"binary\" }), " + arr + "), " + arr + "),",
		},
		{
			name: "SliceOfMap",
			typ:  wiregen.TypeRef[edges.SliceOfMap](),
			want: "items: fc.array(fc.dictionary(fc.string({ unit: \"binary\" }), fc.string({ unit: \"binary\" }), " + dict + "), " + arr + "),",
		},
		{
			name: "MapOfMap",
			typ:  wiregen.TypeRef[edges.MapOfMap](),
			want: "nested: fc.dictionary(fc.string({ unit: \"binary\" }), fc.dictionary(fc.string({ unit: \"binary\" }), fc.integer({ min: " + itoa(lo) + ", max: " + itoa(hi) + " }), " + dict + "), " + dict + "),",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mustGen(t, edgesReg(tc.typ).arbitrariesFile)
			if !strings.Contains(out, tc.want) {
				t.Errorf("%s arbitrary missing %q\n--- output ---\n%s", tc.name, tc.want, out)
			}
		})
	}
}

// TestGenerateArbitraries_RecursionThroughNestedSliceIsCapped: a type reaching
// itself through a slice of slices is depth-capped like a direct self slice,
// and its leaf branch holds the collection empty.
func TestGenerateArbitraries_RecursionThroughNestedSliceIsCapped(t *testing.T) {
	out := mustGen(t, edgesReg(wiregen.TypeRef[edges.SelfNestedSlice]()).arbitrariesFile)
	entry := letrecEntry(t, out, "SelfNestedSlice")
	if !strings.HasPrefix(entry, "fc.oneof(\n    { maxDepth: 5, ") {
		t.Fatalf("SelfNestedSlice arbitrary is not a depth-capped oneof; got:\n%s", entry)
	}
	branches := strings.Split(entry, "\n    fc.record(")
	if len(branches) != 3 {
		t.Fatalf("SelfNestedSlice oneof has %d record branches, want 2 (leaf, full); got:\n%s", len(branches)-1, entry)
	}
	if want := "grid: fc.constant<SelfNestedSlice[][]>([])"; !strings.Contains(branches[1], want) {
		t.Errorf("SelfNestedSlice leaf branch missing %q; leaf:\n%s", want, branches[1])
	}
	if want := `grid: fc.array(fc.array(tie("SelfNestedSlice"), `; !strings.Contains(branches[2], want) {
		t.Errorf("SelfNestedSlice full branch missing %q; full:\n%s", want, branches[2])
	}
}

// TestGenerate_ArbitrariesWrittenOnlyWhenAsked: the option is additive, so a
// consumer that does not ask for the module gets exactly the files it got
// before.
func TestGenerate_ArbitrariesWrittenOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []wiregen.Option
		want bool
	}{
		{"asked", []wiregen.Option{wiregen.WithArbitraries(true)}, true},
		{"declined", []wiregen.Option{wiregen.WithArbitraries(false)}, false},
		{"not named", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := newArbRegistry()
			r.opts = append(r.opts, tc.opts...)
			if err := r.generate(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(dir, "arbitraries.gen.ts"))
			if got := err == nil; got != tc.want {
				t.Errorf("arbitraries.gen.ts written = %v, want %v", got, tc.want)
			}
		})
	}
}
