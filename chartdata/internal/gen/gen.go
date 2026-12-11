// Package gen generates chartdata's TypeScript contract,
// contract/types.gen.ts, and the wiregen manifest that pairs it with the Go wire types, from
// chartdata.WireTypes, chartdata.WireEnums and chartdata.WireUnions. It is a module of its own, so
// wiregen and its dependencies stay out of every chartdata importer's module
// graph.
package gen

import (
	"context"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/wiregen/v3"
)

// Generate writes chartdata's wire types as TypeScript to tsDir, as
// wiregen's types.gen.ts, beside its decoders, validators and manifest.
func Generate(ctx context.Context, tsDir string) error {
	r := registry()
	return r.Generate(ctx, wiregen.WithTSDir(tsDir), wiregen.WithRequireJSONTags(true))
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
