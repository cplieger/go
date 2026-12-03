package wiregen_test

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
	"github.com/cplieger/go/wiregen/v3/testdata/crossref"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// Declaration order is no input: an app that reorders its rows, types,
// enums or events in source must get the same files, so a reorder never
// moves WIRE_VERSION or shows in a golden.

// generatedFiles answers every file one Generate of r writes, by name, a
// table's document among them.
func generatedFiles(t *testing.T, r *testRegistry) map[string]string {
	t.Helper()
	dir := t.TempDir()
	opts := slices.Concat(r.opts, []wiregen.Option{wiregen.WithTSDir(dir)})
	if r.Table != nil {
		opts = append(opts, wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")))
	}
	if err := r.Generate(t.Context(), opts...); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(b)
	}
	return files
}

// requireSameFiles fails for each file got and want differ in, or one only
// one of them holds.
func requireSameFiles(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatal("the baseline wrote no files")
	}
	for name, w := range want {
		g, ok := got[name]
		switch {
		case !ok:
			t.Errorf("%s is missing", name)
		case g != w:
			t.Errorf("%s differs:\n%s", name, firstDiff(g, w))
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s is extra", name)
		}
	}
}

// firstDiff shows the line where a and b part.
func firstDiff(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	start := max(0, i-120)
	return "got  ..." + a[start:min(len(a), i+120)] + "\nwant ..." + b[start:min(len(b), i+120)]
}

// reorders are the orders each test declares its lists in beside the
// fixture's own.
var reorders = []struct {
	name string
	perm func(n int) []int
}{
	{"reversed", func(n int) []int {
		p := make([]int, n)
		for i := range p {
			p[i] = n - 1 - i
		}
		return p
	}},
	{"shuffled", func(n int) []int { return rand.New(rand.NewPCG(1, 2)).Perm(n) }},
}

func identity(n int) []int {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	return p
}

func permute[T any](s []T, perm func(int) []int) []T {
	out := make([]T, len(s))
	for i, j := range perm(len(s)) {
		out[i] = s[j]
	}
	return out
}

func TestDeclarationOrderInvariant(t *testing.T) {
	t.Run("table", func(t *testing.T) {
		want := generatedFiles(t, tableRegistry(t, derivedTable(t)))
		for _, o := range reorders {
			t.Run(o.name, func(t *testing.T) {
				d := derivedTable(t, func(tbl *httpwire.Table) {
					tbl.Endpoints = permute(tbl.Endpoints, o.perm)
					for i := range tbl.Endpoints {
						tbl.Endpoints[i].Events = permute(tbl.Endpoints[i].Events, o.perm)
					}
				})
				requireSameFiles(t, generatedFiles(t, tableRegistry(t, d)), want)
			})
		}
	})
	t.Run("types", func(t *testing.T) {
		types := []wiregen.Type{
			wiregen.TypeRef[basic.User](),
			wiregen.TypeRef[basic.Address](),
			wiregen.TypeRef[basic.Notification](),
			wiregen.TypeRef[basic.HasMap](),
			wiregen.TypeRef[edges.AllKinds](),
			wiregen.TypeRef[edges.CycleA](),
			wiregen.TypeRef[edges.CycleB](),
			wiregen.TypeRef[unions.Holder](),
		}
		enums := []wiregen.EnumRef{
			wiregen.StringEnum[basic.Status](),
			wiregen.StringEnum[basic.Priority](),
			wiregen.StringEnum[edges.MyEnum](),
			wiregen.StringEnum[crossref.Color](),
			wiregen.TextEnum[unions.Kind](),
		}
		reg := func(perm func(int) []int) *testRegistry {
			r := newTestRegistry(wiregen.WithValidatorsImport("./v.js"))
			r.Types = permute(types, perm)
			r.Enums = permute(enums, perm)
			r.Unions = permute([]wiregen.Union{timingUnion(), shapeUnion()}, perm)
			r.Events = permute([]wiregen.Event{
				r.event("notification", "Notification"),
				r.event("user:updated", "User"),
				r.event("holder", "Holder"),
			}, perm)
			return r
		}
		want := generatedFiles(t, reg(identity))
		for _, o := range reorders {
			t.Run(o.name, func(t *testing.T) {
				requireSameFiles(t, generatedFiles(t, reg(o.perm)), want)
			})
		}
	})
}
