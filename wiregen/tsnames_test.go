package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/a"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/b"
	"github.com/cplieger/go/wiregen/v3/testdata/generics"
)

// requireContains fails t for every want out lacks.
func requireContains(t *testing.T, file, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("%s missing %q:\n%s", file, want, out)
		}
	}
}

// Two packages' same-named enums generate side by side once a TSNames entry
// renames one: each keeps its own members, decoder constant and arbitrary.
func TestTSNamesEnums(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome](), wiregen.StringEnum[b.Outcome]()})
	r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[b.Outcome](): "ReportOutcome"}
	requireContains(t, "types", mustGen(t, r.typesFile),
		`export type Outcome = "done-a";`,
		`export type ReportOutcome = "done-b";`,
		`Outcome: ["done-a"],`,
		`ReportOutcome: ["done-b"],`)
	requireContains(t, "arbitraries", mustGen(t, r.arbitrariesFile),
		`export const arbOutcome: fc.Arbitrary<Outcome> = fc.constantFrom("done-a");`,
		`export const arbReportOutcome: fc.Arbitrary<ReportOutcome> = fc.constantFrom("done-b");`)
	// A field of b's Outcome takes its renamed enum and decodes by its members.
	r.Types = []wiregen.Type{wiregen.TypeRef[b.Report]()}
	r.TSNames[wiregen.TypeRef[b.Thing]()] = "ReportThing"
	requireContains(t, "types", mustGen(t, r.typesFile), "outcome: ReportOutcome;", "thing: ReportThing;")
	requireContains(t, "decoders", mustGen(t, r.decodersFile),
		`const REPORT_OUTCOMES = ["done-b"] as const;`,
		`outcome: reqOneOf(o, "outcome", REPORT_OUTCOMES, "$.report"),`)
}

// Two packages' same-named structs generate side by side once a TSNames
// entry renames one, a reached one included: the component, the decoder and
// its error paths, the arbitrary and the manifest follow the TS name.
func TestTSNamesStructs(t *testing.T) {
	r := enumsReg(nil, wiregen.TypeRef[a.Thing](), wiregen.TypeRef[b.Report]())
	r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[b.Thing](): "ReportThing"}
	requireContains(t, "types", mustGen(t, r.typesFile),
		"export interface Thing {\n  x: number;\n}",
		"export interface ReportThing {\n  y: number;\n}",
		"outcome: string;")
	requireContains(t, "decoders", mustGen(t, r.decodersFile),
		"export const decodeThing: Decoder<Thing>",
		`reqNum(o, "x", "$.thing")`,
		"export const decodeReportThing: Decoder<ReportThing>",
		`reqNum(o, "y", "$.report_thing")`,
		`"$.report_thing.y"`,
		`thing: decodeReportThing(reqRaw(o, "thing", "$.report")),`)
	requireContains(t, "arbitraries", mustGen(t, r.arbitrariesFile),
		"export const arbThing: fc.Arbitrary<Thing>",
		"export const arbReportThing: fc.Arbitrary<ReportThing>")
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
	doc := mustGen(t, r.openapiFile)
	if got := prop(t, component(t, doc, "ReportThing"), "y"); !strings.Contains(got, `"integer"`) {
		t.Errorf("ReportThing.y = %s, want b.Thing's field", got)
	}
	if got := prop(t, component(t, doc, "Report"), "thing"); got != `{"$ref":"#/components/schemas/ReportThing"}` {
		t.Errorf("Report.thing = %s", got)
	}
	dir := t.TempDir()
	if err := r.generate(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	got := pairStrings(readManifest(t, dir))
	for _, want := range []string{
		enumsPkg + "/a.Thing types.gen.ts#Thing",
		enumsPkg + "/b.Thing types.gen.ts#ReportThing",
		enumsPkg + "/b.Thing decoders.gen.ts#decodeReportThing",
	} {
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("manifest lacks %q:\n%s", want, strings.Join(got, "\n"))
		}
	}
}

// A listed type takes its TSNames entry as a reached one does.
func TestTSNamesListedType(t *testing.T) {
	r := enumsReg(nil, wiregen.TypeRef[a.Thing](), wiregen.TypeRef[b.Thing]())
	r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[b.Thing](): "ReportThing"}
	requireContains(t, "decoders", mustGen(t, r.decodersFile),
		`reqNum(o, "x", "$.thing")`,
		`reqNum(o, "y", "$.report_thing")`)
}

// A renamed type argument renames the instantiation's derived name, and an
// instantiation takes its own entry in place of the derived one.
func TestTSNamesInstances(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[generics.Holder]()}
	r.TSNames = map[wiregen.Type]string{
		wiregen.TypeRef[generics.Peer]():        "Member",
		wiregen.TypeRef[generics.List[int16]](): "Counts",
	}
	requireContains(t, "types", mustGen(t, r.typesFile),
		"export interface Member {",
		"export interface List_Member {\n  next?: string;\n  items: Member[];",
		"export interface Counts {",
		"peers: List_Member;",
		"counts: Counts;")
	requireContains(t, "decoders", mustGen(t, r.decodersFile),
		`asObject(v, "$.list_member")`,
		`asObject(v, "$.counts")`)
}

// A renamed enum's manifest pairs its TS name with the Go type and its
// constants, never with a same-named symbol.
func TestTSNamesEnumManifest(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome](), wiregen.StringEnum[b.Outcome]()})
	r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[b.Outcome](): "ReportOutcome"}
	dir := t.TempDir()
	if err := r.generate(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(pairStrings(readManifest(t, dir)), "\n")
	for _, want := range []string{
		enumsPkg + "/a.Outcome types.gen.ts#Outcome",
		enumsPkg + "/b.Outcome types.gen.ts#ReportOutcome",
		enumsPkg + "/b.OutcomeDone types.gen.ts#ReportOutcome",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("manifest lacks %q:\n%s", want, got)
		}
	}
}

func TestTSNamesRefusals(t *testing.T) {
	cases := []struct {
		name  string
		names map[wiregen.Type]string
		want  string
	}{
		{
			name:  "a key naming an unregistered type",
			names: map[wiregen.Type]string{wiregen.TypeRef[b.Thing](): "ReportThing"},
			want:  "TSNames renames " + enumsPkg + "/b.Thing, which is not a registered type or enum",
		},
		{
			name:  "a value that is no identifier",
			names: map[wiregen.Type]string{wiregen.TypeRef[a.Outcome](): "Report-Outcome"},
			want:  `TSNames gives ` + enumsPkg + `/a.Outcome the name "Report-Outcome", which is not an identifier`,
		},
		{
			name:  "an empty value",
			names: map[wiregen.Type]string{wiregen.TypeRef[a.Outcome](): ""},
			want:  `TSNames gives ` + enumsPkg + `/a.Outcome the name "", which is not an identifier`,
		},
		{
			name:  "a reserved word",
			names: map[wiregen.Type]string{wiregen.TypeRef[a.Outcome](): "string"},
			want:  `TSNames gives ` + enumsPkg + `/a.Outcome the name "string", which TypeScript reserves`,
		},
		{
			name:  "a key naming no package-level type",
			names: map[wiregen.Type]string{wiregen.TypeRef[[]int](): "Ints"},
			want:  `TSNames key "[]int" names no package-level type`,
		},
		{
			name: "a hand-written key beside TypeRef's",
			names: map[wiregen.Type]string{
				wiregen.TypeRef[a.Outcome]():                "One",
				{PkgPath: enumsPkg + "/a", Name: "Outcome"}: "Two",
			},
			want: "TSNames names " + enumsPkg + "/a.Outcome twice",
		},
		{
			name:  "a rename onto another registered name",
			names: map[wiregen.Type]string{wiregen.TypeRef[a.Outcome](): "Thing"},
			want:  "type " + enumsPkg + "/a.Thing and enum " + enumsPkg + "/a.Outcome both emit the TS identifier Thing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome]()}, wiregen.TypeRef[a.Thing]())
			r.TSNames = tc.names
			err := generateErr(t, r)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
