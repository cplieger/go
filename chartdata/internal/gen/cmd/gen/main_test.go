package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/cplieger/go/chartdata/v2"
)

// module is the chartdata module directory, from this package's.
const module = "../../../.."

func writeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// committedCopy copies chartdata's go.mod and the committed contract into a
// temporary tree.
func committedCopy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, file := range []string{"go.mod", typesFile, manifestFile} {
		data, err := os.ReadFile(filepath.Join(module, file))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, file), data)
	}
	return dir
}

// The contract is types only: CI's drift step stages every *.gen.* file the
// generator leaves in the tree, so a decoder written beside the types file
// would fail it, and the manifest pairs only the types file's exports.
func TestRunWritesTypesOnly(t *testing.T) {
	dir := committedCopy(t)
	if err := run(t.Context(), dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "contract"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{filepath.Base(typesFile), filepath.Base(manifestFile)}; !slices.Equal(names, want) {
		t.Errorf("contract holds %v, want %v", names, want)
	}
}

// The committed manifest is schema version 1 and pairs every wire type with
// its interface in the types file, and nothing with another file.
func TestTheManifestPairsTheContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(module, manifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Generator string `json:"generator"`
		Pairs     []struct {
			Go struct {
				Package string `json:"package"`
				Name    string `json:"name"`
			} `json:"go"`
			TS struct {
				File   string `json:"file"`
				Export string `json:"export"`
			} `json:"ts"`
		} `json:"pairs"`
		Version int `json:"wiregen_manifest"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.Version != 1 || m.Generator != "github.com/cplieger/go/wiregen/v3" {
		t.Errorf("manifest version %d by %q, want 1 by github.com/cplieger/go/wiregen/v3", m.Version, m.Generator)
	}
	paired := map[string]bool{}
	for _, p := range m.Pairs {
		if p.TS.File != filepath.Base(typesFile) {
			t.Errorf("%s.%s pairs with %s#%s, outside the contract", p.Go.Package, p.Go.Name, p.TS.File, p.TS.Export)
		}
		if p.Go.Package == chartdataModule && p.Go.Name == p.TS.Export {
			paired[p.Go.Name] = true
		}
	}
	for _, typ := range chartdata.WireTypes() {
		if !paired[typ.Name()] {
			t.Errorf("no pair of %s with its interface", typ.Name())
		}
	}
}

// TestTheCommittedContractIsCurrent is the contract's drift check: what a
// run writes equals what is committed, and the committed contract holds no
// decoder or validator, which a run never writes there.
func TestTheCommittedContractIsCurrent(t *testing.T) {
	dir := committedCopy(t)
	if err := run(t.Context(), dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, file := range []string{typesFile, manifestFile} {
		want, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(module, file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("the committed %s is stale; run go run ./cmd/gen in chartdata/internal/gen and sync @cplieger/ui's copy", file)
		}
	}
	for _, name := range []string{"decoders.gen.ts", "validators.gen.ts"} {
		if _, err := os.Lstat(filepath.Join(module, "contract", name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("contract/%s is committed, but the contract is types only: delete it", name)
		}
	}
}

// TestRunFindsTheModuleByItsGoMod: run writes into a directory whose go.mod
// declares chartdata, the contract absent included, and refuses any other.
func TestRunFindsTheModuleByItsGoMod(t *testing.T) {
	t.Run("no contract yet", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "go.mod"), []byte("module github.com/cplieger/go/chartdata/v2\n\ngo 1.27.4\n"))
		if err := run(t.Context(), dir); err != nil {
			t.Fatalf("run = %v, want the contract written", err)
		}
		for _, file := range []string{typesFile, manifestFile} {
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Errorf("run wrote no %s: %v", file, err)
			}
		}
	})
	for name, gomod := range map[string]string{
		"no go.mod":         "",
		"the v1 module":     "module github.com/cplieger/go/chartdata\n",
		"another module":    "module github.com/cplieger/go/chartdata/v2/internal/gen\n",
		"a module prefixed": "module github.com/cplieger/go/chartdata/v2extra\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if gomod != "" {
				writeFile(t, filepath.Join(dir, "go.mod"), []byte(gomod))
			}
			if err := run(t.Context(), dir); err == nil {
				t.Error("run = nil, want the directory refused")
			}
		})
	}
	t.Run("a go.mod that cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "go.mod"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), dir); !errors.Is(err, syscall.EISDIR) {
			t.Errorf("run = %v, want the read's EISDIR", err)
		}
	})
}
