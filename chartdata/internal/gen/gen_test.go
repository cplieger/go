package gen_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/chartdata/internal/gen"
	"github.com/cplieger/go/wiregen/v3"
)

// root is the chartdata module directory, from this package's.
const root = "../.."

// The contract is types only, so the decoders and validators a run writes
// beside frame.ts are never committed there.
var uncommitted = []string{"decoders.gen.ts", "validators.gen.ts"}

// TestTheContractIsGenerated is the contract's drift check: frame.ts and
// deadset-edges.json, as committed, are what Generate writes today.
// Regenerate them with UPDATE_GOLDEN=1 go test ./... in this directory.
func TestTheContractIsGenerated(t *testing.T) {
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		// GitHub Actions sets CI for every step
		// (https://docs.github.com/actions/reference/variables-reference).
		if os.Getenv("CI") != "" {
			t.Fatal("UPDATE_GOLDEN=1 is refused in CI, which compares the contract and never writes it")
		}
		update(t, root)
		return
	}
	for _, p := range contractProblems(t, root) {
		t.Errorf("%s; regenerate with UPDATE_GOLDEN=1 go test ./... in chartdata/internal/gen, and sync @cplieger/ui's copy", p)
	}
}

// contractProblems lists how the contract under dir, its contract/frame.ts
// and deadset-edges.json, differs from what Generate writes.
func contractProblems(t *testing.T, dir string) []string {
	t.Helper()
	drift, err := gen.Check(t.Context(), root, filepath.Join(dir, "contract"), filepath.Join(dir, "deadset-edges.json"))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	var out []string
	for _, d := range drift {
		if d.Kind == wiregen.DriftMissing && slices.Contains(uncommitted, filepath.Base(d.File)) {
			continue
		}
		out = append(out, d.String())
	}
	for _, name := range uncommitted {
		p := filepath.Join(dir, "contract", name)
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			out = append(out, p+": present, but the contract is types only")
		}
	}
	return out
}

// update writes contract/frame.ts and deadset-edges.json under dir from a run
// into a temporary tree, leaving the decoders and validators out. The run
// starts from dir's edges file, so its description and hand-written edges,
// which Check accepts, are kept.
func update(t *testing.T, dir string) {
	t.Helper()
	tmp := t.TempDir()
	if err := seedEdges(dir, tmp); err != nil {
		t.Fatal(err)
	}
	if err := gen.Generate(t.Context(), root, filepath.Join(tmp, "contract"), filepath.Join(tmp, "deadset-edges.json")); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, file := range []string{filepath.Join("contract", gen.TypesFile), "deadset-edges.json"} {
		got, err := os.ReadFile(filepath.Join(tmp, file))
		if err != nil {
			t.Fatalf("Generate wrote no %s: %v", file, err)
		}
		writeFile(t, filepath.Join(dir, file), got)
	}
}

// edgesCap is deadset-spec contract/config.schema.json x-max-bytes, the
// largest edges file Generate reads.
const edgesCap = 16 << 20

// seedEdges copies dir's edges file into tmp, if there is one. It reads at
// most one byte past the cap, so a file over it, or one growing past it
// during the copy, is refused without being read whole.
func seedEdges(dir, tmp string) error {
	src, err := os.Open(filepath.Join(dir, "deadset-edges.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, edgesCap+1))
	if err != nil {
		return err
	}
	if len(data) > edgesCap {
		return fmt.Errorf("%s is over the %d-byte edges cap", src.Name(), edgesCap)
	}
	return os.WriteFile(filepath.Join(tmp, "deadset-edges.json"), data, 0o644)
}

func TestUpdateSeedIsCapped(t *testing.T) {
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
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, file), data)
	}
	return dir
}

func TestUpdateKeepsWhatCheckAccepts(t *testing.T) {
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
	if got := contractProblems(t, dir); len(got) != 0 {
		t.Fatalf("the edited contract drifts before the update: %v", got)
	}

	update(t, dir)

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
		t.Errorf("the hand edge after the update = %v, want %v", got, hand)
	}
}

func TestStrayDecodersAndValidatorsDrift(t *testing.T) {
	dir := t.TempDir()
	if err := gen.Generate(t.Context(), root, filepath.Join(dir, "contract"), filepath.Join(dir, "deadset-edges.json")); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got := strings.Join(contractProblems(t, dir), "\n")
	for _, name := range uncommitted {
		if !strings.Contains(got, filepath.Join(dir, "contract", name)) {
			t.Errorf("problems = %q, want %s named", got, name)
		}
	}
}
