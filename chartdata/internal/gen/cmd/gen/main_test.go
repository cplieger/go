package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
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
	for _, file := range []string{"go.mod", typesFile, "deadset-edges.json"} {
		data, err := os.ReadFile(filepath.Join(module, file))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, file), data)
	}
	return dir
}

func TestSeedEdgesIsCapped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		size    int64
		refused bool
	}{
		{"a seed at the cap is copied", edgesCap, false},
		{"a seed one byte over the cap is refused", edgesCap + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, tmp := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "deadset-edges.json"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(filepath.Join(dir, "deadset-edges.json"), tc.size); err != nil {
				t.Fatal(err)
			}
			err := seedEdges(dir, tmp)
			if (err != nil) != tc.refused {
				t.Fatalf("seedEdges = %v, want refused %v", err, tc.refused)
			}
			fi, statErr := os.Stat(filepath.Join(tmp, "deadset-edges.json"))
			switch {
			case tc.refused && !errors.Is(statErr, fs.ErrNotExist):
				t.Errorf("the refused seed was copied: %v", statErr)
			case !tc.refused && (statErr != nil || fi.Size() != tc.size):
				t.Errorf("the copied seed = %v, %v; want %d bytes", fi, statErr, tc.size)
			}
		})
	}
}

func TestRunKeepsHandEdits(t *testing.T) {
	dir := committedCopy(t)
	p := filepath.Join(dir, "deadset-edges.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	const description = "chartdata's edges, kept by hand"
	hand := map[string]any{"because": "kept by hand", "provides": "go://github.com/cplieger/go/chartdata/v2#BinsFrame", "used_by": "ts://./contract/types.gen.ts#BinsFrame"}
	doc["description"] = description
	doc["edges"].(map[string]any)["hand/BinsFrame"] = hand
	data, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, data)

	if err := run(t.Context(), module, dir); err != nil {
		t.Fatalf("run: %v", err)
	}

	data, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var after struct {
		Description string                    `json:"description"`
		Edges       map[string]map[string]any `json:"edges"`
	}
	if err := json.Unmarshal(data, &after); err != nil {
		t.Fatal(err)
	}
	if after.Description != description {
		t.Errorf("description = %q, want %q", after.Description, description)
	}
	if got := after.Edges["hand/BinsFrame"]; got == nil || got["because"] != hand["because"] || got["provides"] != hand["provides"] || got["used_by"] != hand["used_by"] {
		t.Errorf("the hand edge after the run = %v, want %v", got, hand)
	}
}

// The contract is types only: CI's drift step stages every *.gen.* file the
// generator leaves in the tree, so a decoder written beside the types file
// would fail it.
func TestRunWritesTypesOnly(t *testing.T) {
	dir := committedCopy(t)
	if err := run(t.Context(), module, dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "contract"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(typesFile) {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("contract holds %v, want only %s", names, filepath.Base(typesFile))
	}
}

// TestTheCommittedContractIsCurrent is the contract's drift check: what a
// run writes equals what is committed, and the committed contract holds no
// decoder or validator, which a run never writes there.
func TestTheCommittedContractIsCurrent(t *testing.T) {
	dir := committedCopy(t)
	if err := run(t.Context(), module, dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, file := range []string{typesFile, "deadset-edges.json"} {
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
		if err := run(t.Context(), module, dir); err != nil {
			t.Fatalf("run = %v, want the contract written", err)
		}
		for _, file := range []string{typesFile, "deadset-edges.json"} {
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
			if err := run(t.Context(), module, dir); err == nil {
				t.Error("run = nil, want the directory refused")
			}
		})
	}
}
