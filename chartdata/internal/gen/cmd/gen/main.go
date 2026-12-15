// Command gen regenerates chartdata's committed contract,
// contract/types.gen.ts and contract/wiregen-manifest.json. Run it from the
// internal/gen module's directory (go run ./cmd/gen); the package's tests
// fail while the committed contract differs from what it writes.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cplieger/go/chartdata/v2/internal/gen"
	// cplieger/ci's wiregen drift step runs each package main that imports
	// wiregen itself (go-ci.yaml "Wiregen drift"); gen.Generate alone hides it.
	_ "github.com/cplieger/go/wiregen/v3"
	"golang.org/x/mod/modfile"
)

// root is the chartdata module directory, from the internal/gen module's.
const root = "../.."

// typesFile is the committed contract: the types file wiregen writes, under
// contract, and manifestFile the manifest wiregen writes beside it.
var (
	typesFile    = filepath.Join("contract", "types.gen.ts")
	manifestFile = filepath.Join("contract", "wiregen-manifest.json")
)

func main() {
	if err := run(context.Background(), root); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// run writes contract/types.gen.ts and its manifest under dir from a
// Generate into a temporary tree. The contract is types only, so the
// decoders and validators the run also writes stay there, and the manifest
// keeps only the pairs of the types file.
func run(ctx context.Context, dir string) error {
	if err := isChartdata(dir); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "chartdata-gen-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	err = gen.Generate(ctx, filepath.Join(tmp, "contract"))
	if err != nil {
		return err
	}
	types, err := os.ReadFile(filepath.Join(tmp, typesFile))
	if err != nil {
		return err
	}
	manifest, err := os.ReadFile(filepath.Join(tmp, manifestFile))
	if err == nil {
		manifest, err = typesOnly(manifest)
	}
	if err != nil {
		return err
	}
	return writeOut(dir, map[string][]byte{typesFile: types, manifestFile: manifest})
}

// isChartdata refuses dir unless its go.mod declares the chartdata module.
func isChartdata(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	case err == nil && modfile.ModulePath(data) == chartdataModule:
		return nil
	}
	return fmt.Errorf("%s is not the %s module; run from chartdata/internal/gen", dir, chartdataModule)
}

// chartdataModule is the module the contract belongs to.
const chartdataModule = "github.com/cplieger/go/chartdata/v2"

// typesOnly keeps the manifest's pairs whose export is in the types file,
// laid out as wiregen writes the manifest. It refuses a schema version
// other than 1, whose layout it keeps.
func typesOnly(manifest []byte) ([]byte, error) {
	var m struct {
		Generator string            `json:"generator"`
		Pairs     []json.RawMessage `json:"pairs"`
		Version   int               `json:"wiregen_manifest"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, fmt.Errorf("the wiregen manifest: %w", err)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("the wiregen manifest is schema version %d, not 1", m.Version)
	}
	kept := []json.RawMessage{}
	for _, raw := range m.Pairs {
		var p struct {
			TS struct {
				File string `json:"file"`
			} `json:"ts"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("the wiregen manifest: %w", err)
		}
		if p.TS.File == filepath.Base(typesFile) {
			kept = append(kept, raw)
		}
	}
	pairs, err := json.MarshalIndent(kept, "  ", "  ")
	if err != nil {
		return nil, err
	}
	generator, err := json.Marshal(m.Generator)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "{\n  \"wiregen_manifest\": %d,\n  \"generator\": %s,\n  \"pairs\": %s\n}\n", m.Version, generator, pairs)
	return b.Bytes(), nil
}

// writeOut writes each file, by its path below dir.
func writeOut(dir string, files map[string][]byte) error {
	out, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := out.MkdirAll(filepath.Dir(typesFile), 0o755); err != nil {
		return err
	}
	for name, data := range files {
		if err := out.WriteFile(name, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}
