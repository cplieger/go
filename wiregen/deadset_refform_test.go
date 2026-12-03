package wiregen_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
)

// Every expected side is spelled by deadset-spec v8.0.0-dev.75
// contract/grammar/symbol-ref.md "Path segments": a Go import-path element
// keeps ASCII letters, digits, '.', '_', '~' and '-'; a TypeScript segment
// keeps every byte of a well-formed UTF-8 sequence except those of the unsafe
// set, rule 5's whitespace, '#', '%', '*', '?' and '/'; every other byte is
// '%' and two uppercase hex digits.
func TestDeadsetRefForm(t *testing.T) {
	t.Run("a Go package path holding '+' and '~'", func(t *testing.T) {
		root, pkg := edgesProject(t, `{"name": "app"}`)
		dir := filepath.Join(root, "w+x~y")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "wire.go"), wireSource)
		odd := strings.TrimSuffix(pkg, "/wire") + "/w+x~y"
		doc, err := generateEdges(t, root, wireRegistry(odd, "User"))
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		_, edges := readEdges(t, doc)
		want := "go://" + strings.TrimSuffix(pkg, "/wire") + "/w%2Bx~y#User"
		if got := edges["wiregen/User"].Provides; got != want {
			t.Errorf("wiregen/User provides = %q, want %q", got, want)
		}
		if got := edges["wiregen/User/Name"].Provides; got != strings.TrimSuffix(want, "#User")+"#User.Name" {
			t.Errorf("wiregen/User/Name provides = %q", got)
		}
	})

	for _, tc := range []struct{ name, file, dir, want string }{
		{"'#' in a file", "a#b.ts", "wire", "wire/a%23b.ts"},
		{"a space in a file", "my file.ts", "wire", "wire/my%20file.ts"},
		{"'*' in a file", "x*.ts", "wire", "wire/x%2A.ts"},
		{"'%' in a file", "100%.ts", "wire", "wire/100%25.ts"},
		{"brackets kept", "[id].tsx", "wire", "wire/[id].tsx"},
		{"non-ASCII kept", "größe.ts", "wire", "wire/größe.ts"},
		{"'?' in a directory", "types.gen.ts", "q?", "q%3F/types.gen.ts"},
		{"U+00A0 in a directory", "types.gen.ts", "nb\u00a0sp", "nb%C2%A0sp/types.gen.ts"},
		{"U+202E in a directory", "types.gen.ts", "rlo\u202e", "rlo%E2%80%AE/types.gen.ts"},
		{"U+3000 in a directory", "types.gen.ts", "ideo\u3000sp", "ideo%E3%80%80sp/types.gen.ts"},
		{"byte 0xFF in a directory", "types.gen.ts", "bad\xff", "bad%FF/types.gen.ts"},
		{"a zero-width space kept", "types.gen.ts", "zw\u200bsp", "zw\u200bsp/types.gen.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, pkg := edgesProject(t, `{"name": "app"}`)
			tsDir := filepath.Join(root, "web", "src", tc.dir)
			if err := os.MkdirAll(tsDir, 0o755); err != nil {
				t.Skipf("this file system holds no directory %q: %v", tc.dir, err)
			}
			// Windows stores names as UTF-16 and turns an invalid UTF-8 byte
			// into U+FFFD, so the directory must read back under its own name.
			if !dirHolds(t, filepath.Dir(tsDir), tc.dir) {
				t.Skipf("this file system stores %q under another name", tc.dir)
			}
			probe := filepath.Join(tsDir, tc.file)
			if err := os.WriteFile(probe, nil, 0o644); err != nil {
				t.Skipf("this file system holds no file %q: %v", tc.file, err)
			}
			if err := os.Remove(probe); err != nil {
				t.Fatal(err)
			}
			r := wireRegistry(pkg, "User")
			err := r.Generate(t.Context(), wiregen.WithTSDir(tsDir), wiregen.WithTypesFile(tc.file), wiregen.WithDeadsetEdges(root))
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(root, "deadset-edges.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, edges := readEdges(t, string(data))
			if got, want := edges["wiregen/User"].UsedBy, "ts://app/src/"+tc.want+"#User"; got != want {
				t.Errorf("wiregen/User used_by = %q, want %q", got, want)
			}
		})
	}
}

// dirHolds reports whether parent lists an entry named exactly name.
func dirHolds(t *testing.T, parent, name string) bool {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == name {
			return true
		}
	}
	return false
}

// deadset-spec v8.0.0-dev.75 contract/config.schema.json x-max-bytes: deadset
// refuses an edges document over 16777216 bytes before reading it whole.
const edgesCap = 16777216

func TestEdgesFileOverCapRefused(t *testing.T) {
	t.Run("a sparse file one byte over", func(t *testing.T) {
		root, pkg := edgesProject(t, `{"name": "app"}`)
		name := filepath.Join(root, "deadset-edges.json")
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(edgesCap + 1); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		err = wireRegistry(pkg, "User").Generate(t.Context(), wiregen.WithTSDir(filepath.Join(root, "web", "src", "wire")), wiregen.WithDeadsetEdges(root))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(edgesCap)) || !strings.Contains(err.Error(), name) {
			t.Errorf("Generate = %v, want the file refused naming it and the %d-byte cap", err, edgesCap)
		}
		if fi, statErr := os.Stat(name); statErr != nil || fi.Size() != edgesCap+1 {
			t.Errorf("the refused file changed: %v", statErr)
		}
	})

	// A document of exactly the cap that already holds the generated edges
	// is read and written back unchanged; one byte more is refused.
	t.Run("exactly the cap, then one byte over", func(t *testing.T) {
		root, pkg := edgesProject(t, `{"name": "app"}`)
		name := filepath.Join(root, "deadset-edges.json")
		writeFile(t, name, `{"description": "", "edges": {}}`)
		base := mustGenerateEdges(t, root, wireRegistry(pkg, "User"))
		full := strings.Replace(base, `"description": ""`, `"description": "`+strings.Repeat("x", edgesCap-len(base))+`"`, 1)
		if len(full) != edgesCap {
			t.Fatalf("built %d bytes, want %d", len(full), edgesCap)
		}
		writeFile(t, name, full)
		if got := mustGenerateEdges(t, root, wireRegistry(pkg, "User")); got != full {
			t.Error("regenerating a document of exactly the cap changed it")
		}
		writeFile(t, name, strings.Replace(full, `"x`, `"xx`, 1))
		if _, err := generateEdges(t, root, wireRegistry(pkg, "User")); err == nil || !strings.Contains(err.Error(), fmt.Sprint(edgesCap)) {
			t.Errorf("Generate = %v, want a document one byte over the cap refused", err)
		}
	})

	// Check reads the edges file as Generate does, so one over the cap is an
	// error, as a non-regular output is, rather than a drift.
	t.Run("Check refuses a document over the cap", func(t *testing.T) {
		root, pkg := edgesProject(t, `{"name": "app"}`)
		name := filepath.Join(root, "deadset-edges.json")
		base := mustGenerateEdges(t, root, wireRegistry(pkg, "User"))
		writeFile(t, name, base+strings.Repeat(" ", edgesCap+1-len(base)))
		_, err := wireRegistry(pkg, "User").Check(t.Context(), wiregen.WithTSDir(filepath.Join(root, "web", "src", "wire")), wiregen.WithDeadsetEdges(root))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(edgesCap)) || !strings.Contains(err.Error(), name) {
			t.Errorf("Check = %v, want the file refused naming it and the cap", err)
		}
	})

	// A document under the cap whose rewrite would pass it is refused rather
	// than written, since neither deadset nor the next Generate would read it.
	t.Run("a rewrite past the cap", func(t *testing.T) {
		root, pkg := edgesProject(t, `{"name": "app"}`)
		name := filepath.Join(root, "deadset-edges.json")
		in := `{"description": "` + strings.Repeat("x", edgesCap-100) + `"}`
		writeFile(t, name, in)
		got, err := generateEdges(t, root, wireRegistry(pkg, "User"))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(edgesCap)) {
			t.Errorf("Generate = %v, want the rewrite refused naming the cap", err)
		}
		if got != in {
			t.Error("the document was rewritten past the cap")
		}
	})
}
