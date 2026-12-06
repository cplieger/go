// Command gen regenerates chartdata's committed contract,
// contract/types.gen.ts and deadset-edges.json. Run it from the internal/gen
// module's directory (go run ./cmd/gen), as CI's drift step does before
// diffing the tree.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cplieger/go/chartdata/internal/gen"
)

// root is the chartdata module directory, from the internal/gen module's.
const root = "../.."

// typesFile is the committed contract: the types file wiregen writes, under
// contract.
var typesFile = filepath.Join("contract", "types.gen.ts")

// edgesCap is deadset-spec contract/config.schema.json x-max-bytes, the
// largest edges file Generate reads.
const edgesCap = 16 << 20

func main() {
	if err := run(context.Background(), root, root); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// run writes contract/types.gen.ts and deadset-edges.json under dir from a
// Generate over the chartdata module at module into a temporary tree. The contract is types only, so the
// decoders and validators the run also writes stay there. The run starts
// from dir's edges file, so its description and hand-written edges are kept.
func run(ctx context.Context, module, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, typesFile)); err != nil {
		return fmt.Errorf("%s holds no chartdata contract; run from chartdata/internal/gen: %w", dir, err)
	}
	tmp, err := os.MkdirTemp("", "chartdata-gen-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := seedEdges(dir, tmp); err != nil {
		return err
	}
	if err := gen.Generate(ctx, module, filepath.Join(tmp, "contract"), filepath.Join(tmp, "deadset-edges.json")); err != nil {
		return err
	}
	return copyOut(tmp, dir)
}

// copyOut copies the committed files from tmp into dir.
func copyOut(tmp, dir string) error {
	out, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer out.Close()
	for _, file := range []string{typesFile, "deadset-edges.json"} {
		data, err := os.ReadFile(filepath.Join(tmp, file))
		if err == nil {
			err = out.WriteFile(file, data, 0o600)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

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
	return os.WriteFile(filepath.Join(tmp, "deadset-edges.json"), data, 0o600)
}
