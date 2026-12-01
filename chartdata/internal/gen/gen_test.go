package gen_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/chartdata/internal/gen"
	"github.com/cplieger/go/wiregen/v3"
)

// root is the chartdata module directory, from this package's.
const root = "../.."

// TestTheContractIsGenerated is the contract's drift check: frame.ts and
// deadset-edges.json, as committed, are what Generate writes today.
// Regenerate them with UPDATE_GOLDEN=1 go test ./... in this directory.
func TestTheContractIsGenerated(t *testing.T) {
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		update(t)
		return
	}
	drift, err := gen.Check(t.Context(), root, filepath.Join(root, "contract"), filepath.Join(root, "deadset-edges.json"))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	// The contract is types only, so the decoders and validators a run
	// writes beside frame.ts are never committed there.
	uncommitted := map[string]bool{"decoders.gen.ts": true, "validators.gen.ts": true}
	for _, d := range drift {
		if d.Kind == wiregen.DriftMissing && uncommitted[filepath.Base(d.File)] {
			continue
		}
		t.Errorf("%s; regenerate with UPDATE_GOLDEN=1 go test ./... in chartdata/internal/gen, and sync @cplieger/ui's copy", d)
	}
}

// update writes frame.ts and deadset-edges.json from a run into a temporary
// tree, leaving the decoders and validators out of the module.
func update(t *testing.T) {
	tmp := t.TempDir()
	if err := gen.Generate(t.Context(), root, filepath.Join(tmp, "contract"), filepath.Join(tmp, "deadset-edges.json")); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, file := range []string{filepath.Join("contract", gen.TypesFile), "deadset-edges.json"} {
		got, err := os.ReadFile(filepath.Join(tmp, file))
		if err != nil {
			t.Fatalf("Generate wrote no %s: %v", file, err)
		}
		if err := os.WriteFile(filepath.Join(root, file), got, 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}
}
