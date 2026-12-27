package wiregen

import (
	"context"
	"slices"

	"github.com/cplieger/go/httpwire"
)

// renderPass splits the output of a table with rows an adapter admits: the
// document holds every row, and the TS files leave those rows out, since the
// adapter's library has a client of its own.
type renderPass uint8

const (
	passWhole renderPass = iota
	passDocument
	passClient
)

// render answers every file Generate writes, and the generator that names
// their directory.
func (r *Registry) render(ctx context.Context, opts []Option) (*generator, []genFile, error) {
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if o.tsDir == "" || !r.admitsRows() {
		g, _, files, err := r.renderPass(ctx, opts)
		return g, files, err
	}
	doc, engine, files, err := r.renderPass(ctx, slices.Concat(opts, []Option{func(o *options) { o.pass = passDocument }}))
	if err != nil {
		return nil, nil, err
	}
	g, _, client, err := r.renderPass(ctx, slices.Concat(opts, []Option{func(o *options) {
		o.pass, o.wire, o.admittedOnly = passClient, doc.wireVersion, doc.admittedOnly(engine)
	}}))
	if err != nil {
		return nil, nil, err
	}
	return g, append(files, slices.DeleteFunc(client, func(f genFile) bool { return !f.ts })...), nil
}

// admitsRows reports whether r's table has a row its adapter admits.
func (r *Registry) admitsRows() bool {
	return r.Table != nil && slices.ContainsFunc(tableRows(r.Table), func(row *httpwire.Endpoint) bool { return r.Table.AdmittedBy(row) != "" })
}

// admittedOnly is every type and enum that only rows an adapter admits
// reach, which the client pass leaves out though the registry lists it.
func (g *generator) admittedOnly(engine *astEngine) map[Type]bool {
	only, shared := map[Type]bool{}, map[Type]bool{}
	for i := range g.endpoints {
		into := shared
		if g.endpoints[i].admittedBy != "" {
			into = only
		}
		for _, slot := range g.endpoints[i].typeSlots() {
			engine.name(into, *slot)
		}
	}
	for _, ev := range g.Events {
		engine.name(shared, ev.Data)
	}
	engine.name(shared, g.errorEnvelope)
	// Types holds each reached type too: one no admitted row reaches is
	// listed for its own sake, and keeps what its fields name.
	for _, wt := range g.Types {
		if !only[wt.named()] {
			engine.name(shared, wt)
		}
	}
	for wt := range shared {
		delete(only, wt)
	}
	return only
}

// name records in seen wt and every type and enum its fields name, at any
// depth.
func (e *astEngine) name(seen map[Type]bool, wt Type) {
	wt = wt.named()
	if wt == (Type{}) || seen[wt] {
		return
	}
	seen[wt] = true
	ti := e.byType[wt]
	if ti == nil {
		return // an enum
	}
	for _, top := range ti.graphFields() {
		for f := top; f != nil; f = f.Elem {
			e.name(seen, f.Ref)
			if f.KeyText != nil {
				e.name(seen, f.KeyText.Ref)
			}
		}
	}
}

// dropAdmittedOnly takes what only admitted rows reach off a client pass's
// lists.
func (g *generator) dropAdmittedOnly() {
	drop := g.o.admittedOnly
	g.Types = slices.DeleteFunc(g.Types, func(t Type) bool { return drop[t.named()] })
	g.Enums = slices.DeleteFunc(g.Enums, func(e EnumRef) bool { return drop[e.Type.named()] })
	g.Unions = slices.DeleteFunc(g.Unions, func(u Union) bool { return drop[u.Type.named()] })
}
