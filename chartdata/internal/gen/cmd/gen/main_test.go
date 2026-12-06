package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/chartdata/internal/gen"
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

// committedCopy copies the committed contract into a temporary tree.
func committedCopy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, file := range []string{filepath.Join("contract", gen.TypesFile), "deadset-edges.json"} {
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
	hand := map[string]any{"because": "kept by hand", "provides": "go://github.com/cplieger/go/chartdata#BinsFrame", "used_by": "ts://./contract/frame.ts#BinsFrame"}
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
// generator leaves in the tree, so a decoder written beside frame.ts would
// fail it.
func TestRunWritesTypesOnly(t *testing.T) {
	dir := committedCopy(t)
	if err := run(t.Context(), module, dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "contract"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != gen.TypesFile {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("contract holds %v, want only %s", names, gen.TypesFile)
	}
}

func TestRunRefusesADirectoryWithoutTheContract(t *testing.T) {
	if err := run(t.Context(), module, t.TempDir()); err == nil {
		t.Error("run = nil, want a directory holding no contract refused")
	}
}
