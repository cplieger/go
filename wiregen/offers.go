package wiregen

import (
	"go/types"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpwire"
	"golang.org/x/tools/go/packages"
)

// The members of an offer beside what it holds, as httpwire names them.
const (
	offerCall        = "call"
	offerBlocked     = "blocked"
	offerBlockedFrom = "blocked_from"
)

// offeredCall is one call a struct of httpwire.Offers offers, in field order,
// with the codes that can block it. The union that carries the calls has two
// cases for each, open and blocked, in that order.
type offeredCall struct {
	name  string
	codes []string
}

// resolveOffers makes fi a reference to the named list that n, an
// httpwire.Offers[S], is on the wire, which takes S's name.
func (e *astEngine) resolveOffers(n *types.Named, fi *fieldInfo) {
	s, ok := types.Unalias(n.TypeArgs().At(0)).(*types.Named)
	if !ok {
		fi.refuse(types.TypeString(n, nil) + " offers the calls of an unnamed struct; declare a named one")
		return
	}
	ref, name, full, registered := e.gen.namedRef(s)
	if !e.offers[ref] {
		if registered {
			fi.refuse(full + " is what an httpwire.Offers offers, and is registered as a type of its own too; give one of them a type of its own")
			return
		}
		if why := e.registerReached(s); why != "" {
			fi.refuse(why)
			return
		}
		if e.offers == nil {
			e.offers = map[Type]bool{}
		}
		ref, name, _, _ = e.gen.namedRef(s)
		e.offers[ref] = true
	}
	fi.Kind, fi.TSType, fi.Ref, fi.RefName = kindStruct, name, ref, name
}

// planOffers plans ti, whose struct st names each call an httpwire.Offers
// offers, as the union of how each stands. httpwire.Derive has held st to
// its rule already; a struct it never saw is refused here.
func (e *astEngine) planOffers(ti *typeInfo, st *types.Struct, pkg *packages.Package, allPkgs map[string]*packages.Package) {
	full := goName(ti.Type)
	ti.Union = &unionInfo{tag: offerCall, offers: []offeredCall{}}
	members := func(t types.Type, at string) []*fieldInfo {
		s, ok := t.Underlying().(*types.Struct)
		if !ok {
			e.refusals = append(e.refusals, at+": an offer holds a struct")
			return nil
		}
		fields := e.resolveStructFields(t, s, pkg, allPkgs)
		out := make([]*fieldInfo, len(fields))
		for i := range fields {
			out[i] = &fields[i]
			for _, why := range slices.Concat(fields[i].Refusals, fields[i].OutRefusals) {
				e.refusals = append(e.refusals, at+"."+fields[i].GoName+": "+why)
			}
		}
		return out
	}
	blocked := members(allPkgs[httpwirePath].Types.Scope().Lookup("BlockedOffer").Type(), full)
	for i := range st.NumFields() {
		f, call := st.Field(i), reflect.StructTag(st.Tag(i)).Get("offer")
		o, ok := types.Unalias(f.Type()).(*types.Named)
		if !ok || !isNamed(o, httpwirePath, "Offer") || call == "" {
			e.refusals = append(e.refusals, full+"."+f.Name()+": is no httpwire.Offer with an offer tag")
			continue
		}
		codes, served, why := e.gen.offerCodes(call)
		if why != "" {
			e.refusals = append(e.refusals, full+"."+f.Name()+": "+why)
		}
		if !served {
			continue
		}
		tag := &fieldInfo{Kind: kindString, TSType: tsString, WireName: offerCall, GoName: f.Name(), Doc: findFieldDoc(f, pkg, allPkgs)}
		held := members(o.TypeArgs().At(0), full+"."+f.Name())
		ti.Union.cases = append(ti.Union.cases,
			unionCase{value: call, own: append([]*fieldInfo{tag}, held...)},
			unionCase{value: call, own: append([]*fieldInfo{tag}, blocked...)})
		ti.Union.offers = append(ti.Union.offers, offeredCall{name: call, codes: codes})
	}
}

// offerCodes is every code an offer of row call can be blocked with. Nothing
// offers a row that an adapter brings and the table skips, so it is not
// served, and why refuses a call that no table names.
func (g *generator) offerCodes(call string) (codes []string, served bool, why string) {
	if g.Table == nil {
		return nil, false, "offers " + call + ", which is no row of a table: set Registry.Table"
	}
	i := slices.IndexFunc(g.Table.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == call })
	switch {
	case i < 0 && slices.ContainsFunc(g.Table.Adapters, func(u httpwire.AdapterUse) bool { return slices.Contains(u.Skip, call) }):
		return nil, false, ""
	case i < 0:
		return nil, false, "offers " + call + ", which is no row of the table"
	}
	for _, code := range httpwire.OfferCodes(g.Table, &g.Table.Endpoints[i]) {
		codes = append(codes, string(code))
	}
	return codes, true, ""
}

func hasMember(fields []*fieldInfo, name string) bool {
	return slices.ContainsFunc(fields, func(f *fieldInfo) bool { return f.WireName == name })
}

// eachOffer calls fn for each call ti offers, with its open and its blocked
// case.
func (ti *typeInfo) eachOffer(fn func(i int, call offeredCall, open, blocked *unionCase)) {
	for i, call := range ti.Union.offers {
		fn(i, call, &ti.Union.cases[2*i], &ti.Union.cases[2*i+1])
	}
}

// emitOffersDecoder writes the decoder of a list of offers: each by its
// call, blocked where it names a code and no time from which on, and none
// for a call the client does not know, which a later version of the API
// offers.
func (g *generator) emitOffersDecoder(w *strings.Builder, ti *typeInfo, used *usedIdents) {
	tn, path := ti.Name, "$."+pathName(ti.Name)
	used.typeRef(tn)
	w.WriteString("export const " + decoderName(tn) + ": Decoder<" + tn + "> = (v) => {\n")
	if len(ti.Union.offers) == 0 {
		// Every call it could offer is one the table skips.
		used.helper("asArray")
		w.WriteString("  asArray(v, \"" + path + "\");\n  return [];\n};\n\n")
		return
	}
	for _, h := range []string{"asObject", "own", helperDecodeArray} {
		used.helper(h)
	}
	w.WriteString("  const one = (e: unknown): " + tn + "[number] | undefined => {\n")
	w.WriteString("    const o = asObject(e, \"" + path + "\");\n")
	w.WriteString("    const blocked = own(o, \"" + offerBlocked + "\") !== undefined && own(o, \"" + offerBlockedFrom + "\") === undefined;\n")
	w.WriteString("    switch (own(o, \"" + offerCall + "\")) {\n")
	ti.eachOffer(func(_ int, call offeredCall, open, blocked *unionCase) {
		lit := "\"" + tsStringLiteral(call.name) + "\""
		lead := tsLiteralKey(offerCall) + ": " + lit
		is := "globalThis.Extract<" + tn + "[number], { " + offerCall + ": " + lit
		w.WriteString("      case " + lit + ": {\n        if (blocked) {\n")
		g.emitArm(w, "        ", is+"; "+offerBlocked+": string }>", lead, blocked, path, used)
		w.WriteString("        }\n")
		g.emitArm(w, "      ", "globalThis.Exclude<"+is+" }>, { "+offerBlocked+": string }>", lead, open, path, used)
		w.WriteString("      }\n")
	})
	w.WriteString("      default:\n        return undefined;\n    }\n  };\n")
	w.WriteString("  return " + helperDecodeArray + "(v, one, \"" + path + "\").filter((e) => e !== undefined);\n};\n\n")
}

func (g *generator) emitArm(w *strings.Builder, indent, outType, lead string, uc *unionCase, path string, used *usedIdents) {
	var body strings.Builder
	g.emitFieldDecodes(&body, outType, lead, uc.own[1:], path, used)
	for line := range strings.Lines(body.String()) {
		w.WriteString(indent + line)
	}
}

// arbForOffers draws each call at most once, open or blocked by one of its
// codes.
func (g *generator) arbForOffers(m form, recursive bool) string {
	if len(m.ti.Union.offers) == 0 {
		return "fc.constant<" + m.ti.Name + ">([])"
	}
	var calls []string
	m.ti.eachOffer(func(i int, call offeredCall, _, _ *unionCase) {
		fixed := map[string]string{offerCall: "fc.constant(\"" + tsStringLiteral(call.name) + "\" as const)"}
		var arms []string
		if len(call.codes) > 0 {
			fixed[offerBlocked] = "fc.constantFrom(\"" + strings.Join(call.codes, "\", \"") + "\")"
			arms = append(arms, g.arbRecord(m.fields[2*i+1], m.in, "      ", nil, fixed))
		}
		for _, open := range openDraws(m.fields[2*i]) {
			arms = append(arms, g.arbRecord(open, m.in, "      ", nil, fixed))
		}
		calls = append(calls, "fc.option(fc.oneof("+strings.Join(arms, ", ")+"), { nil: undefined })")
	})
	list := "fc.tuple(\n    " + strings.Join(calls, ",\n    ") + ",\n  ).map((l) => l.filter((e) => e !== undefined))"
	if !recursive {
		return list
	}
	return "fc.oneof(\n    " + arbRecursionCap + ",\n    fc.constant([]),\n    " + list + ",\n  )"
}

// openDraws are the members an open offer is drawn with: its own, and where
// it can end at a known time, once with both the time and the code and once
// with neither.
func openDraws(open []*fieldInfo) [][]*fieldInfo {
	if !hasMember(open, offerBlockedFrom) {
		return [][]*fieldInfo{open}
	}
	var with, without []*fieldInfo
	for _, f := range open {
		if f.WireName != offerBlocked && f.WireName != offerBlockedFrom {
			with, without = append(with, f), append(without, f)
			continue
		}
		end := *f
		end.CaseRequired = true
		with = append(with, &end)
	}
	return [][]*fieldInfo{with, without}
}

// offersSchemas are the components of a list of offers: one for each call,
// whose members beside call depend on how it stands, and the list, which
// may gain a call.
func (b *docBuilder) offersSchemas(ti *typeInfo) map[string]any {
	name := b.componentName(ti.Type, dirResponse)
	out := map[string]any{}
	var refs []any
	mapping := map[string]any{}
	ti.eachOffer(func(_ int, call offeredCall, open, blocked *unionCase) {
		fields := slices.Clone(open.own)
		for _, f := range blocked.own {
			if !hasMember(fields, f.WireName) {
				fields = append(fields, f)
			}
		}
		s := b.objectSchema(fields, dirResponse, map[string]any{
			offerCall:    map[string]any{kwConst: call.name},
			offerBlocked: map[string]any{kwType: schemaString, kwOpenEnum: append([]string{}, call.codes...)},
		})
		s[kwRequired] = []any{offerCall}
		var holds []any
		for _, f := range open.own[1:] {
			if !f.optional() {
				holds = append(holds, f.WireName)
			}
		}
		if len(holds) > 0 {
			s[kwOfferHolds] = holds
		}
		ref := componentsRef + name + "." + call.name
		out[name+"."+call.name] = s
		refs = append(refs, map[string]any{kwRef: ref})
		mapping[call.name] = ref
	})
	if len(refs) == 0 {
		out[name] = map[string]any{kwType: schemaArray, "maxItems": 0}
		return out
	}
	out[name] = map[string]any{kwType: schemaArray, kwItems: map[string]any{
		kwOneOf: refs, kwDiscrim: map[string]any{kwPropertyName: offerCall, kwMapping: mapping}, kwOpenUnion: true,
	}}
	return out
}
