package wiregen_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/generics"
	wire "github.com/cplieger/go/wiregen/v3/testdata/manifestwire"
)

// manifestPair is one pair of wiregen-manifest.json, schema version 1.
type manifestPair struct {
	Go struct {
		Package string `json:"package"`
		Name    string `json:"name"`
	} `json:"go"`
	TS struct {
		File   string `json:"file"`
		Export string `json:"export"`
	} `json:"ts"`
}

func (p manifestPair) String() string {
	return p.Go.Package + "." + p.Go.Name + " " + p.TS.File + "#" + p.TS.Export
}

// readManifest reads dir's manifest, refusing a member outside the schema.
func readManifest(t *testing.T, dir string) []manifestPair {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "wiregen-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Pairs     *[]manifestPair `json:"pairs"`
		Generator string          `json:"generator"`
		Version   int             `json:"wiregen_manifest"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("the manifest does not parse: %v\n%s", err, data)
	}
	if m.Version != 1 || m.Generator != "github.com/cplieger/go/wiregen/v3" || m.Pairs == nil {
		t.Fatalf("manifest version %d, generator %q, pairs %v; want 1, github.com/cplieger/go/wiregen/v3 and a list", m.Version, m.Generator, m.Pairs)
	}
	return *m.Pairs
}

func pairStrings(pairs []manifestPair) []string {
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.String()
	}
	return out
}

// The expected pairs follow the schema: one per generated export behind a
// Go top-level declaration, a type with its interface, decoder and
// arbitrary, an enum with its alias, ENUM_VALUES and arbitrary, and each
// enum constant, a repeated value's included, with the alias and
// ENUM_VALUES that hold its value. Embeds, aliases of struct literals,
// fields and union case payloads are no top-level export.
func TestManifest(t *testing.T) {
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/manifestwire"
	r := &wiregen.Registry{
		Enums: []wiregen.EnumRef{wiregen.StringEnum[wire.Status](), wiregen.StringEnum[wire.Priority]()},
		Types: []wiregen.Type{wiregen.TypeRef[wire.User](), wiregen.TypeRef[wire.Event](), wiregen.TypeRef[wire.Other]()},
	}
	dir := t.TempDir()
	if err := r.Generate(t.Context(), wiregen.WithTSDir(dir), wiregen.WithArbitraries(true)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var want []string
	for _, p := range []struct{ name, file, export string }{
		{"Event", "arbitraries.gen.ts", "arbEvent"},
		{"Event", "decoders.gen.ts", "decodeEvent"},
		{"Event", "types.gen.ts", "Event"},
		{"Other", "arbitraries.gen.ts", "arbOther"},
		{"Other", "decoders.gen.ts", "decodeOther"},
		{"Other", "types.gen.ts", "Other"},
		{"Priority", "arbitraries.gen.ts", "arbPriority"},
		{"Priority", "types.gen.ts", "ENUM_VALUES"},
		{"Priority", "types.gen.ts", "Priority"},
		{"PriorityLow", "types.gen.ts", "ENUM_VALUES"},
		{"PriorityLow", "types.gen.ts", "Priority"},
		{"Status", "arbitraries.gen.ts", "arbStatus"},
		{"Status", "types.gen.ts", "ENUM_VALUES"},
		{"Status", "types.gen.ts", "Status"},
		{"StatusActive", "types.gen.ts", "ENUM_VALUES"},
		{"StatusActive", "types.gen.ts", "Status"},
		{"StatusBanned", "types.gen.ts", "ENUM_VALUES"},
		{"StatusBanned", "types.gen.ts", "Status"},
		{"StatusDefault", "types.gen.ts", "ENUM_VALUES"},
		{"StatusDefault", "types.gen.ts", "Status"},
		{"User", "arbitraries.gen.ts", "arbUser"},
		{"User", "decoders.gen.ts", "decodeUser"},
		{"User", "types.gen.ts", "User"},
	} {
		want = append(want, pkg+"."+p.name+" "+p.file+"#"+p.export)
	}
	if got := pairStrings(readManifest(t, dir)); !slices.Equal(got, want) {
		t.Errorf("pairs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The members are written in the schema's order, two-space indented, with
// LF line ends and a final newline, and a registry with no Go symbol writes
// an empty list.
func TestManifest_EmptyRegistry(t *testing.T) {
	dir := t.TempDir()
	if err := (&wiregen.Registry{}).Generate(t.Context(), wiregen.WithTSDir(dir)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "wiregen-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "{\n  \"wiregen_manifest\": 1,\n  \"generator\": \"github.com/cplieger/go/wiregen/v3\",\n  \"pairs\": []\n}\n"
	if string(got) != want {
		t.Errorf("manifest = %q, want %q", got, want)
	}
}

// An instantiation's exports pair with the generic's declaration, as Go
// declares no symbol per instance.
func TestManifest_PairsAnInstanceWithItsOrigin(t *testing.T) {
	r := &wiregen.Registry{Types: []wiregen.Type{
		wiregen.TypeRef[generics.Peer](),
		wiregen.TypeRef[generics.List[generics.Peer]](),
		wiregen.TypeRef[generics.List[generics.List[generics.Peer]]](),
	}}
	dir := t.TempDir()
	if err := r.Generate(t.Context(), wiregen.WithTSDir(dir)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var want []string
	for _, p := range []struct{ name, file, export string }{
		{"List", "decoders.gen.ts", "decodeList_List_Peer"},
		{"List", "decoders.gen.ts", "decodeList_Peer"},
		{"List", "types.gen.ts", "List_List_Peer"},
		{"List", "types.gen.ts", "List_Peer"},
		{"Peer", "decoders.gen.ts", "decodePeer"},
		{"Peer", "types.gen.ts", "Peer"},
	} {
		want = append(want, genericsPkg+"."+p.name+" "+p.file+"#"+p.export)
	}
	if got := pairStrings(readManifest(t, dir)); !slices.Equal(got, want) {
		t.Errorf("pairs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The table fixture's endpoint descriptors pair with the types their rows
// name, ERROR_CODES with the detail types it decodes, and every pair names
// an export its file declares.
func TestManifest_Table(t *testing.T) {
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/table"
	dir := t.TempDir()
	if err := tableRegistry(t, derivedTable(t)).generate(t.Context(), dir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	pairs := readManifest(t, dir)
	got := pairStrings(pairs)
	for _, want := range []string{
		pkg + ".NoteParams client.gen.ts#notesReadEndpoint",
		pkg + ".Note client.gen.ts#notesReadEndpoint",
		pkg + ".ArrFailure client.gen.ts#ERROR_CODES",
		pkg + ".ArrFailure client.gen.ts#jobsStartEndpoint",
		pkg + ".Note types.gen.ts#Note",
		pkg + ".Note decoders.gen.ts#decodeNote",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no pair %s in:\n%s", want, strings.Join(got, "\n"))
		}
	}
	if !slices.IsSortedFunc(pairs, func(a, b manifestPair) int {
		return strings.Compare(a.Go.Package+"\x00"+a.Go.Name+"\x00"+a.TS.File+"\x00"+a.TS.Export, b.Go.Package+"\x00"+b.Go.Name+"\x00"+b.TS.File+"\x00"+b.TS.Export)
	}) {
		t.Errorf("pairs are not sorted:\n%s", strings.Join(got, "\n"))
	}
	files := map[string]string{}
	for _, p := range pairs {
		if _, ok := files[p.TS.File]; !ok {
			b, err := os.ReadFile(filepath.Join(dir, p.TS.File))
			if err != nil {
				t.Fatalf("%s names %s: %v", p, p.TS.File, err)
			}
			files[p.TS.File] = string(b)
		}
		decl := regexp.MustCompile(`(?m)^export (type|interface|const|function) ` + regexp.QuoteMeta(p.TS.Export) + `\b`)
		if !decl.MatchString(files[p.TS.File]) {
			t.Errorf("%s: %s exports no %s", p, p.TS.File, p.TS.Export)
		}
	}
}

// Each run rewrites the manifest whole, so nothing a stale one held
// survives.
func TestManifest_RewritesAStaleFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "wiregen-manifest.json"), `{"wiregen_manifest": 1, "pairs": [{"go": {"package": "x", "name": "Gone"}, "ts": {"file": "types.gen.ts", "export": "Gone"}}], "extra": true}`)
	r := &wiregen.Registry{Types: []wiregen.Type{wiregen.TypeRef[wire.Other]()}}
	if err := r.Generate(t.Context(), wiregen.WithTSDir(dir)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got := pairStrings(readManifest(t, dir))
	if want := []string{
		"github.com/cplieger/go/wiregen/v3/testdata/manifestwire.Other decoders.gen.ts#decodeOther",
		"github.com/cplieger/go/wiregen/v3/testdata/manifestwire.Other types.gen.ts#Other",
	}; !slices.Equal(got, want) {
		t.Errorf("pairs = %v, want %v", got, want)
	}
}

// A .gen.ts file in the TS directory that is none of wiregen's is another
// generator's or a hand edit, which the manifest cannot describe, so
// Generate refuses before writing anything; wiregen's own files from an
// earlier run are replaced.
func TestManifest_RefusesAForeignGeneratedFile(t *testing.T) {
	r := &wiregen.Registry{Types: []wiregen.Type{wiregen.TypeRef[wire.Other]()}}
	t.Run("foreign", func(t *testing.T) {
		for _, name := range []string{"api.gen.ts", "Schema.GEN.TS"} {
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				writeFile(t, filepath.Join(dir, name), "export const x = 1;\n")
				err := r.Generate(t.Context(), wiregen.WithTSDir(dir))
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Generate = %v, want an error naming %s", err, name)
				}
				if _, err := os.Lstat(filepath.Join(dir, "types.gen.ts")); err == nil {
					t.Error("types.gen.ts was written beside the refused file")
				}
			})
		}
	})
	t.Run("wiregen's own", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"types.gen.ts", "events.gen.ts", "client.gen.ts", "helper.ts"} {
			writeFile(t, filepath.Join(dir, name), "// stale\n")
		}
		if err := r.Generate(t.Context(), wiregen.WithTSDir(dir)); err != nil {
			t.Fatalf("Generate = %v, want wiregen's own files replaced", err)
		}
	})
}

// A run that writes no TS writes no manifest.
func TestManifest_NoTSDirWritesNone(t *testing.T) {
	dir := t.TempDir()
	r := tableRegistry(t, derivedTable(t))
	if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), wiregen.WithRequireJSONTags(false)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "wiregen-manifest.json")); err == nil {
		t.Error("a run with no TS directory wrote a manifest")
	}
}
