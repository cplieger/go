package wiregen

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// draws is the arbitrary model: one entry per planned type under its TS
// name, drawing the answer form, or the request form of a type only a
// request publishes; and a request entry of its own, `<Name>.request`, for
// each type a request draws apart from that one. A TS name is an
// identifier, so no registered or derived name can take a request entry's
// key. Every tie, edge, rank and recursion cap reads the entries.
type draws struct {
	// request maps each type a request draws apart to its request entry.
	request map[Type]string
	model   []form
}

const undrawnRemedy = "otherwise type the member json.RawMessage in its case struct, or generate without WithArbitraries(true)"

// drawPlan is planDraws' state: each form's fields, planned once
// (formFields), the types a request draws, and for each the case member
// that first reached it, "" for one a published request form reaches.
type drawPlan struct {
	e       *astEngine
	in      *inputs
	planned map[*inputs]map[Type][][]*fieldInfo
	reached map[Type]bool
	origin  map[Type]string
}

// planDraws plans the arbitrary model (draws) from the forms a request
// reaches through the fields its draws read. With arbitraries on, it
// refuses a raw member a request draws whose case member the planner could
// not plan, and a field a request draws only through such a member whose
// reader need not read the form the client sends, at the member that
// reaches it.
func (e *astEngine) planDraws() error {
	in := e.requestForms()
	p := &drawPlan{e: e, in: in, planned: map[*inputs]map[Type][][]*fieldInfo{nil: {}, in: {}}, reached: map[Type]bool{}, origin: map[Type]string{}}
	for i := range e.gen.endpoints {
		p.reach(e.gen.endpoints[i].Request, "")
	}
	e.draws = p.model(p.apart())
	if !e.gen.o.arbitraries {
		return nil
	}
	return p.refusals()
}

// fields are form fin's fields of ti (formFields).
func (p *drawPlan) fields(ti *typeInfo, fin *inputs) [][]*fieldInfo {
	f, ok := p.planned[fin][ti.Type]
	if !ok {
		f = formFields(ti, fin)
		p.planned[fin][ti.Type] = f
	}
	return f
}

// reach records t and every type its request draws reach, from the case
// member from names, which a union's planned case member takes over.
func (p *drawPlan) reach(t Type, from string) {
	if t = t.named(); t == (Type{}) || p.reached[t] {
		return
	}
	p.reached[t], p.origin[t] = true, from
	ti := p.e.byType[t]
	for i, fields := range p.fields(ti, p.in) {
		for _, f := range fields {
			via := from
			if u := ti.Union; via == "" && u != nil && u.cases[i].drawIn[f.WireName] == f {
				via = fmt.Sprintf("union %s: case %q member %q", goName(t), u.cases[i].value, f.WireName)
			}
			for _, r := range refFields(f) {
				p.reach(r.Ref, via)
			}
		}
	}
}

// primaryIn reports whether t's primary entry draws its request form: a
// request carries it and no answer does.
func (p *drawPlan) primaryIn(t Type) bool {
	return p.in.used[t][dirRequest] && !p.in.used[t][dirResponse]
}

// apart is the reached types whose request draws differ from their
// answer's, to a fixpoint over the references.
func (p *drawPlan) apart() map[Type]bool {
	apart := map[Type]bool{}
	for changed := true; changed; {
		changed = false
		for _, ti := range p.e.types {
			if t := ti.Type; p.reached[t] && !apart[t] && !p.primaryIn(t) && formsApart(p.fields(ti, nil), p.fields(ti, p.in), ti.Map != nil, p.in, apart) {
				apart[t], changed = true, true
			}
		}
	}
	return apart
}

// model is the draws: every type's primary entry and the request entry of
// each type in apart, sorted by entry.
func (p *drawPlan) model(apart map[Type]bool) *draws {
	d := &draws{request: map[Type]string{}}
	for _, ti := range p.e.types {
		primary := form{ti: ti, name: ti.Name, entry: ti.Name}
		if p.primaryIn(ti.Type) {
			primary.in = p.in
		}
		primary.fields = p.fields(ti, primary.in)
		d.model = append(d.model, primary)
		if apart[ti.Type] {
			name := tsUnknown
			if p.in.used[ti.Type][dirRequest] {
				name = p.in.name(ti.Type)
			}
			key := ti.Name + ".request"
			d.request[ti.Type] = key
			d.model = append(d.model, form{ti: ti, in: p.in, name: name, entry: key, fields: p.fields(ti, p.in)})
		}
	}
	// The types are sorted by TS name only after every check has run.
	slices.SortFunc(d.model, func(a, b form) int { return cmp.Compare(a.entry, b.entry) })
	return d
}

// refusals are the arbitraries-on refusals planDraws states.
func (p *drawPlan) refusals() error {
	var errs []error
	for _, ti := range p.e.types {
		if !p.reached[ti.Type] {
			continue
		}
		errs = append(errs, undrawnRefusals(ti)...)
		if !p.in.used[ti.Type][dirRequest] {
			for _, why := range ti.inRefusals(goName(ti.Type)) {
				errs = append(errs, fmt.Errorf("wiregen: %s draws %s; %s", p.origin[ti.Type], why, undrawnRemedy))
			}
		}
	}
	return errors.Join(errs...)
}

// undrawnRefusals are the refusals of union ti's case members no request
// draw plans.
func undrawnRefusals(ti *typeInfo) []error {
	if ti.Union == nil {
		return nil
	}
	var errs []error
	for i := range ti.Union.cases {
		uc := &ti.Union.cases[i]
		for _, name := range slices.Sorted(maps.Keys(uc.undrawn)) {
			errs = append(errs, fmt.Errorf("wiregen: union %s: case %q member %q has no request draw: %s; %s", goName(ti.Type), uc.value, name, uc.undrawn[name], undrawnRemedy))
		}
	}
	return errs
}

// refFields lists the fields, f or its collections' elements, that name a
// registered struct or named map.
func refFields(f *fieldInfo) []*fieldInfo {
	switch {
	case f == nil:
		return nil
	case f.Kind == kindStruct || f.mapRef():
		return []*fieldInfo{f}
	case f.Kind == kindSlice || f.Kind == kindMap:
		return refFields(f.Elem)
	}
	return nil
}

// formsApart reports whether a type's request draws differ from its
// answer's at some position its arbitrary draws (formFields), given the
// types in apart: a named map's at its value, an element.
func formsApart(answer, request [][]*fieldInfo, named bool, in *inputs, apart map[Type]bool) bool {
	if named {
		return drawApart(answer[0][0].Elem, request[0][0].Elem, in, true, apart)
	}
	for i := range answer {
		for j := range answer[i] {
			if drawApart(answer[i][j], request[i][j], in, false, apart) {
				return true
			}
		}
	}
	return false
}

// drawApart reports whether answer copy a and request copy r of one field
// draw apart, as a member or, with elem, a collection element: by presence,
// null, a raw member's null or its case member's plan, an open enum, or a
// reference to a type in apart.
func drawApart(a, r *fieldInfo, in *inputs, elem bool, apart map[Type]bool) bool {
	switch {
	case !elem && a.mayOmit(nil) != r.mayOmit(in), a.mayBeNull(nil, elem) != r.mayBeNull(in, elem):
		return true
	case a.Kind == kindRaw:
		return r.Kind != kindRaw || !elem && a.rawNull(nil) != r.rawNull(in)
	case a.Kind == kindStruct || a.mapRef():
		return apart[a.Ref]
	case a.Kind == kindEnum:
		// A request holds only the values an open enum lists.
		return in.engine.gen.enums[a.Ref].open
	case a.Kind == kindSlice || a.Kind == kindMap:
		return drawApart(a.Elem, r.Elem, in, true, apart)
	}
	return false
}

// formFields are the fields form in's arbitrary of ti draws: one list per
// union case (caseDraws), in case order, or one list of a struct's fields,
// or of a named map's dictionary field.
func formFields(ti *typeInfo, in *inputs) [][]*fieldInfo {
	switch {
	case ti.Map != nil:
		return [][]*fieldInfo{{ti.Map}}
	case ti.Union != nil:
		out := make([][]*fieldInfo, len(ti.Union.cases))
		for i := range ti.Union.cases {
			out[i] = caseDraws(ti, &ti.Union.cases[i], in)
		}
		return out
	}
	return [][]*fieldInfo{structFields(ti)}
}

func structFields(ti *typeInfo) []*fieldInfo {
	out := make([]*fieldInfo, len(ti.Fields))
	for i := range ti.Fields {
		out[i] = &ti.Fields[i]
	}
	return out
}

// caseDraws are the fields union case uc draws in the form in names: its
// fields (caseFields), and in a request, the case member's plan in place of
// each raw member the case types otherwise.
func caseDraws(ti *typeInfo, uc *unionCase, in *inputs) []*fieldInfo {
	fields := ti.caseFields(uc, in != nil)
	if in == nil {
		return fields
	}
	for i, f := range fields {
		if p := uc.drawIn[f.WireName]; p != nil {
			fields[i] = p
		}
	}
	return fields
}
