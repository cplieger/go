package wiregen_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// TestOutputsByOption: WithOpenAPIFiles writes the document and WithTSDir the
// TS files, each exactly when its option is set; a run that writes nothing, a
// TS-only input without WithTSDir and a types-only registry without it are
// refused naming the cause.
// written lists every file under root, slash-separated and sorted.
func written(t *testing.T, root string) []string {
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

func TestOutputsByOption(t *testing.T) {
	table := func(t *testing.T) *wiregen.Registry {
		t.Helper()
		return &tableRegistry(t, derivedTable(t)).Registry
	}
	typesOnly := func() *wiregen.Registry {
		return &wiregen.Registry{Types: []wiregen.Type{wiregen.TypeRef[client.Item]()}}
	}
	// The fixture table has a stream row, so its events module is written.
	tsFiles := []string{"wire/client.gen.ts", "wire/decoders.gen.ts", "wire/events.gen.ts", "wire/types.gen.ts", "wire/validators.gen.ts", "wire/wiregen-manifest.json"}

	t.Run("document only", func(t *testing.T) {
		root := t.TempDir()
		r := table(t)
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(root, "doc", "openapi.json")), refFiles(filepath.Join(root, "doc"))); err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if got, want := written(t, root), []string{"doc/api-reference.html", "doc/api-reference.md", "doc/openapi.json"}; !slices.Equal(got, want) {
			t.Errorf("Generate wrote %q, want the document and its reference alone", got)
		}
		both := t.TempDir()
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(both, "openapi.json")), refFiles(both), wiregen.WithTSDir(filepath.Join(both, "wire"))); err != nil {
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
		dir := t.TempDir()
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir)); err != nil {
			t.Errorf("Generate = %v, want no refusal of a TS name no file carries", err)
		}
	})
	t.Run("document only ignores a TS reserved word", func(t *testing.T) {
		r := table(t)
		r.Types = append(r.Types, wiregen.Type{PkgPath: "github.com/cplieger/go/wiregen/v3/testdata/edges", Name: "object"})
		dir := t.TempDir()
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir)); err != nil {
			t.Errorf("Generate = %v, want no refusal of a TS name no file carries", err)
		}
	})
	t.Run("TS only", func(t *testing.T) {
		root := t.TempDir()
		if err := typesOnly().Generate(t.Context(), wiregen.WithTSDir(filepath.Join(root, "wire"))); err != nil {
			t.Fatalf("Generate: %v", err)
		}
		want := []string{"wire/decoders.gen.ts", "wire/types.gen.ts", "wire/validators.gen.ts", "wire/wiregen-manifest.json"}
		if got := written(t, root); !slices.Equal(got, want) {
			t.Errorf("Generate wrote %q, want %q", got, want)
		}
	})
	t.Run("both", func(t *testing.T) {
		root := t.TempDir()
		err := table(t).Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")), refFiles(root), wiregen.WithTSDir(filepath.Join(root, "wire")))
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		want := append([]string{"api-reference.html", "api-reference.md", "openapi.json"}, tsFiles...)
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

// TestWithReferenceFiles: a Table's document is written with both reference
// pages, and a missing option, an empty path or a path another output holds
// is refused before anything is written.
func TestWithReferenceFiles(t *testing.T) {
	table := func(t *testing.T) *wiregen.Registry {
		t.Helper()
		return &tableRegistry(t, derivedTable(t)).Registry
	}
	t.Run("written beside the document", func(t *testing.T) {
		root := t.TempDir()
		err := table(t).Generate(t.Context(),
			wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")),
			wiregen.WithReferenceFiles(filepath.Join(root, "ref", "api-reference.html"), filepath.Join(root, "ref", "api-reference.md")))
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if got, want := written(t, root), []string{"openapi.json", "ref/api-reference.html", "ref/api-reference.md"}; !slices.Equal(got, want) {
			t.Fatalf("Generate wrote %q, want %q", got, want)
		}
		doc, _ := os.ReadFile(filepath.Join(root, "openapi.json"))
		version := httpwire.WireVersion(doc)
		page, _ := os.ReadFile(filepath.Join(root, "ref", "api-reference.html"))
		if !strings.HasPrefix(string(page), "<!DOCTYPE html>") || !strings.Contains(string(page), `<meta name="wire-version" content="`+version+`">`) {
			t.Errorf("the HTML page is not the reference of the written document %s", version)
		}
		md, _ := os.ReadFile(filepath.Join(root, "ref", "api-reference.md"))
		if !strings.HasPrefix(string(md), "# Fixture 1.0.0\n") || !strings.Contains(string(md), version) {
			t.Errorf("the Markdown page is not the reference of the written document %s:\n%.200s", version, md)
		}
	})

	for _, tc := range []struct {
		name string
		reg  func(t *testing.T) *wiregen.Registry
		opts func(root string) []wiregen.Option
		want string
	}{
		{"a Table without it", table, func(root string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json"))}
		}, "wiregen: a Table needs WithReferenceFiles: every document is written with its reference"},
		{"an empty HTML path", table, func(root string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")), wiregen.WithReferenceFiles("", filepath.Join(root, "r.md"))}
		}, "wiregen: WithReferenceFiles names an empty path"},
		{"an empty Markdown path", table, func(root string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")), wiregen.WithReferenceFiles(filepath.Join(root, "r.html"), "")}
		}, "wiregen: WithReferenceFiles names an empty path"},
		{"two equal paths", table, func(root string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")), wiregen.WithReferenceFiles(filepath.Join(root, "r"), filepath.Join(root, "r"))}
		}, "are one file"},
		{"the document's path", table, func(root string) []wiregen.Option {
			doc := filepath.Join(root, "openapi.json")
			return []wiregen.Option{wiregen.WithOpenAPIFiles(doc), wiregen.WithReferenceFiles(doc, filepath.Join(root, "r.md"))}
		}, "are one file"},
		{"a TS file's path", table, func(root string) []wiregen.Option {
			return []wiregen.Option{
				wiregen.WithTSDir(filepath.Join(root, "wire")), wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")),
				wiregen.WithReferenceFiles(filepath.Join(root, "r.html"), filepath.Join(root, "wire", "types.gen.ts")),
			}
		}, "are one file"},
		{"a registry with no Table", func(*testing.T) *wiregen.Registry {
			return &wiregen.Registry{Types: []wiregen.Type{wiregen.TypeRef[client.Item]()}}
		}, func(root string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithTSDir(filepath.Join(root, "wire")), wiregen.WithReferenceFiles(filepath.Join(root, "r.html"), filepath.Join(root, "r.md"))}
		}, "wiregen: WithReferenceFiles renders a Table's document and needs a Table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			err := tc.reg(t).Generate(t.Context(), tc.opts(root)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Generate = %v, want %q", err, tc.want)
			}
			if got := written(t, root); len(got) > 0 {
				t.Errorf("a refused Generate wrote %q", got)
			}
		})
	}
}
