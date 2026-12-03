// Package gen generates chartdata's TypeScript contract, contract/frame.ts,
// and the deadset edges that pair it with the Go wire types, from
// chartdata.WireTypes, chartdata.WireEnums and chartdata.WireUnions. It is a module of its own, so
// wiregen and its dependencies stay out of every chartdata importer's module
// graph.
package gen

import (
	"context"

	"github.com/cplieger/go/chartdata"
	"github.com/cplieger/go/wiregen/v3"
)

// TypesFile is the name of the generated TypeScript types file.
const TypesFile = "frame.ts"

// Generate writes chartdata's wire types as TypeScript to tsDir, as
// TypesFile, beside wiregen's decoders and validators, and the deadset edges
// file at edges, whose directory must hold tsDir. root is the chartdata
// module directory, the target deadset analyses.
func Generate(ctx context.Context, root, tsDir, edges string) error {
	r := registry()
	return r.Generate(ctx, options(root, tsDir, edges)...)
}

// Check lists each file Generate with the same arguments would change.
func Check(ctx context.Context, root, tsDir, edges string) ([]wiregen.Drift, error) {
	r := registry()
	return r.Check(ctx, options(root, tsDir, edges)...)
}

func registry() wiregen.Registry {
	var r wiregen.Registry
	for _, t := range chartdata.WireTypes() {
		r.Types = append(r.Types, wiregen.TypeOf(t))
	}
	for _, t := range chartdata.WireEnums() {
		r.Enums = append(r.Enums, wiregen.EnumRef{Type: wiregen.TypeOf(t)})
	}
	for _, u := range chartdata.WireUnions() {
		r.Unions = append(r.Unions, wiregen.Union{Type: wiregen.TypeOf(u.Type), Tag: u.Tag, Cases: u.Cases})
	}
	return r
}

func options(root, tsDir, edges string) []wiregen.Option {
	return []wiregen.Option{
		wiregen.WithTSDir(tsDir),
		wiregen.WithTypesFile(TypesFile),
		wiregen.WithRequireJSONTags(true),
		wiregen.WithDeadsetEdges(root),
		wiregen.WithDeadsetEdgesFile(edges),
	}
}
