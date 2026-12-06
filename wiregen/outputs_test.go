package wiregen_test

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
)

// Two outputs at one path, however spelled, are refused before anything is
// written: the second would silently replace the first.
func TestGenerate_RefusesOutputCollisions(t *testing.T) {
	cases := []struct {
		name string
		opts func(t *testing.T, dir string) []wiregen.Option
		want string
	}{
		{"an OpenAPI path onto a TS file", func(t *testing.T, dir string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "types.gen.ts"))}
		}, "the types and openapi files"},
		{"two OpenAPI paths", func(t *testing.T, dir string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "x.json"), filepath.Join(dir, "..", filepath.Base(dir), "x.json"))}
		}, "the openapi and openapi files"},
		{"a symlinked directory onto the TS directory", func(t *testing.T, dir string) []wiregen.Option {
			if err := os.Symlink(".", filepath.Join(dir, "alias")); err != nil {
				t.Fatal(err)
			}
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "alias", "types.gen.ts"))}
		}, "the types and openapi files"},
		{"an OpenAPI path climbing out of a symlink", func(t *testing.T, dir string) []wiregen.Option {
			if runtime.GOOS == "windows" {
				t.Skip(`Windows resolves ".." lexically, so a\link\..\types.gen.ts is a\types.gen.ts and nothing collides (TestGenerate_ClimbingOutOfASymlinkIsLexicalOnWindows)`)
			}
			for _, d := range []string{"a", "sub"} {
				if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join("..", "sub"), filepath.Join(dir, "a", "link")); err != nil {
				t.Fatal(err)
			}
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "a", "link") + string(filepath.Separator) + ".." + string(filepath.Separator) + "types.gen.ts")}
		}, "the types and openapi files"},
		{"an OpenAPI name differing only in case", func(t *testing.T, dir string) []wiregen.Option {
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "Types.gen.ts"))}
		}, "the types and openapi files"},
		{"a case variant of an existing file", func(t *testing.T, dir string) []wiregen.Option {
			writeFile(t, filepath.Join(dir, "types.gen.ts"), "old")
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "Types.gen.ts"))}
		}, "the types and openapi files"},
		{"a hard link to an existing file", func(t *testing.T, dir string) []wiregen.Option {
			writeFile(t, filepath.Join(dir, "types.gen.ts"), "old")
			if err := os.Link(filepath.Join(dir, "types.gen.ts"), filepath.Join(dir, "link.json")); err != nil {
				t.Fatal(err)
			}
			return []wiregen.Option{wiregen.WithOpenAPIFiles(filepath.Join(dir, "link.json"))}
		}, "the types and openapi files"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := newTestRegistry(c.opts(t, dir)...)
			before := tree(t, dir)
			r.Types = []wiregen.Type{wiregen.TypeRef[basic.Address]()}
			r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "1"}
			err := r.Generate(t.Context(), append(r.opts, wiregen.WithTSDir(dir))...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want a refusal naming %s", err, c.want)
			}
			if after := tree(t, dir); !maps.Equal(before, after) {
				t.Errorf("a refused Generate changed the directory from %v to %v", before, after)
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tree maps every path below dir to its content, or to "dir" or "link".
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			got[rel] = "link"
		case d.IsDir():
			got[rel] = "dir"
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			got[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Every generated module shares one namespace with the others, which it
// imports, so two generated names alike are refused instead of emitting TS
// that does not compile or shadows a binding.
func TestGenerate_RefusesIdentifierCollisions(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *testRegistry)
		want  string
	}{
		{"a type named as another's decoder", func(r *testRegistry) {
			r.Types = append(r.Types, wiregen.Type{PkgPath: clashPkg, Name: "decodeAddress"})
		}, "type github.com/cplieger/go/wiregen/v3/testdata/basic.Address and type " + clashPkg + ".decodeAddress both emit the TS identifier decodeAddress"},
		{"a type named as a validators export", func(r *testRegistry) {
			r.Types = append(r.Types, wiregen.Type{PkgPath: clashPkg, Name: "asObject"})
		}, "the validators module and type " + clashPkg + ".asObject both emit the TS identifier asObject"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newTestRegistry()
			r.Types = []wiregen.Type{wiregen.TypeRef[basic.Address]()}
			c.setup(r)
			err := generateErr(t, r)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want a refusal containing %q", err, c.want)
			}
		})
	}
}

// TestFixedOutputs: each TS output has one fixed name in the TS directory,
// opens with the fixed header and imports the others by their relative .js
// specifier, which TypeScript's nodenext and bundler resolution map to the
// .ts file; the client calls the one transport, @cplieger/reactive/fetch
// (client-contract "What wiregen writes").
func TestFixedOutputs(t *testing.T) {
	r := fullReg(t)
	r.Constants = []wiregen.Const{{TSName: "LIMIT", Value: 1}}
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	dir := t.TempDir()
	if err := r.generate(t.Context(), dir); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	const header = "// Code generated by wiregen. DO NOT EDIT.\n\n"
	outputs := map[string][]string{
		"types.gen.ts":       nil,
		"validators.gen.ts":  nil,
		"decoders.gen.ts":    {"./validators.gen.js", "./types.gen.js"},
		"events.gen.ts":      {"./decoders.gen.js", "./types.gen.js", "./validators.gen.js"},
		"constants.gen.ts":   nil,
		"client.gen.ts":      {"@cplieger/reactive/fetch", "./decoders.gen.js", "./types.gen.js"},
		"arbitraries.gen.ts": {"fast-check", "./types.gen.js"},
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := slices.Sorted(maps.Keys(outputs)); !slices.Equal(names, want) {
		t.Errorf("the TS directory holds %v, want %v", names, want)
	}
	from := regexp.MustCompile(`(?m)^(?:import|export)\b[^;]*\bfrom "([^"]+)";$`)
	for file, imports := range outputs {
		t.Run(file, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(b), header) {
				t.Errorf("%s opens with %q, want the fixed header", file, firstLines(string(b), 2))
			}
			got := map[string]bool{}
			for _, m := range from.FindAllStringSubmatch(string(b), -1) {
				got[m[1]] = true
				if _, ok := outputs[strings.TrimPrefix(strings.TrimSuffix(m[1], ".js"), "./")+".ts"]; strings.HasPrefix(m[1], ".") && !ok {
					t.Errorf("%s imports %q, which is no generated module's relative specifier", file, m[1])
				}
			}
			for _, want := range imports {
				if !got[want] {
					t.Errorf("%s does not import %q; it imports %v", file, want, slices.Sorted(maps.Keys(got)))
				}
			}
		})
	}
}
