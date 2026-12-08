package wiregen_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// TestOutputsByOption: WithOpenAPIFiles writes the document and WithTSDir the
// TS files, each exactly when its option is set; a run that writes nothing, a
// TS-only input without WithTSDir and a types-only registry without it are
// refused naming the cause.
func TestOutputsByOption(t *testing.T) {
	// written lists every file under root, slash-separated and sorted.
	written := func(t *testing.T, root string) []string {
		t.Helper()
		var got []string
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(root, path)
				got = append(got, filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return got
	}
	table := func(t *testing.T) *wiregen.Registry {
		t.Helper()
		return &tableRegistry(t, derivedTable(t)).Registry
	}
	typesOnly := func() *wiregen.Registry {
		return &wiregen.Registry{Types: []wiregen.Type{wiregen.TypeRef[client.Item]()}}
	}
	// The fixture table has a stream row, so its events module is written.
	tsFiles := []string{"wire/client.gen.ts", "wire/decoders.gen.ts", "wire/events.gen.ts", "wire/types.gen.ts", "wire/validators.gen.ts"}

	t.Run("document only", func(t *testing.T) {
		root := t.TempDir()
		r := table(t)
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(root, "doc", "openapi.json"))); err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if got := written(t, root); !slices.Equal(got, []string{"doc/openapi.json"}) {
			t.Errorf("Generate wrote %q, want the document alone", got)
		}
		both := t.TempDir()
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(both, "openapi.json")), wiregen.WithTSDir(filepath.Join(both, "wire"))); err != nil {
			t.Fatalf("Generate with both outputs: %v", err)
		}
		alone, _ := os.ReadFile(filepath.Join(root, "doc", "openapi.json"))
		with, _ := os.ReadFile(filepath.Join(both, "openapi.json"))
		if string(alone) != string(with) {
			t.Error("the document written alone differs from the one written beside the TS files")
		}
	})
	t.Run("document only ignores a TS identifier clash", func(t *testing.T) {
		r := table(t)
		r.Types = append(r.Types, wiregen.TypeRef[clash.ENDPOINTS]())
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json"))); err != nil {
			t.Errorf("Generate = %v, want no refusal of a TS name no file carries", err)
		}
	})
	t.Run("document only ignores a TS reserved word", func(t *testing.T) {
		r := table(t)
		r.Types = append(r.Types, wiregen.Type{PkgPath: "github.com/cplieger/go/wiregen/v3/testdata/edges", Name: "object"})
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json"))); err != nil {
			t.Errorf("Generate = %v, want no refusal of a TS name no file carries", err)
		}
	})
	t.Run("TS only", func(t *testing.T) {
		root := t.TempDir()
		if err := typesOnly().Generate(t.Context(), wiregen.WithTSDir(filepath.Join(root, "wire"))); err != nil {
			t.Fatalf("Generate: %v", err)
		}
		want := []string{"wire/decoders.gen.ts", "wire/types.gen.ts", "wire/validators.gen.ts"}
		if got := written(t, root); !slices.Equal(got, want) {
			t.Errorf("Generate wrote %q, want %q", got, want)
		}
	})
	t.Run("both", func(t *testing.T) {
		root := t.TempDir()
		err := table(t).Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")), wiregen.WithTSDir(filepath.Join(root, "wire")))
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		want := append([]string{"openapi.json"}, tsFiles...)
		slices.Sort(want)
		if got := written(t, root); !slices.Equal(got, want) {
			t.Errorf("Generate wrote %q, want %q", got, want)
		}
	})

	doc := func(t *testing.T) wiregen.Option {
		return wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json"))
	}
	for _, tc := range []struct {
		name string
		reg  func(t *testing.T) *wiregen.Registry
		opts func(t *testing.T) []wiregen.Option
		want string
	}{
		{
			"neither output", table, func(*testing.T) []wiregen.Option { return nil },
			"wiregen: Generate writes nothing: set WithOpenAPIFiles, WithTSDir or both",
		},
		{"arbitraries without a TS directory", table, func(t *testing.T) []wiregen.Option {
			return []wiregen.Option{doc(t), wiregen.WithArbitraries(true)}
		}, "WithArbitraries writes a TS file and needs WithTSDir"},
		{"deadset edges without a TS directory", table, func(t *testing.T) []wiregen.Option {
			return []wiregen.Option{doc(t), wiregen.WithDeadsetEdges(t.TempDir())}
		}, "WithDeadsetEdges pairs Go symbols with TS files and needs WithTSDir"},
		{
			"constants without a TS directory", func(t *testing.T) *wiregen.Registry {
				r := table(t)
				r.Constants = []wiregen.Const{{TSName: "X", Value: 1}}
				return r
			}, func(t *testing.T) []wiregen.Option { return []wiregen.Option{doc(t)} },
			"Registry.Constants are written to constants.gen.ts and need WithTSDir",
		},
		{
			"a types-only registry without a TS directory", func(*testing.T) *wiregen.Registry {
				r := typesOnly()
				r.OpenAPI = fixtureInfo()
				return r
			}, func(t *testing.T) []wiregen.Option { return []wiregen.Option{doc(t)} },
			"a Registry with no Table writes types only and needs WithTSDir",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.reg(t).Generate(t.Context(), tc.opts(t)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Generate = %v, want %q", err, tc.want)
			}
		})
	}
}
