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
	model []form
	// request maps each type a request draws apart to its request entry.
	request map[Type]string
}

// planDraws plans the arbitrary model (draws) from the forms a request
// reaches through the fields its draws read (drawFields). With arbitraries
// on, it refuses a raw member a request draws whose case member the planner
// could not plan, and a field a request draws only through such a member
// whose reader need not read the form the client sends.
func (e *astEngine) planDraws() error {
	in := e.requestForms()
	reached := map[Type]bool{}
	var reach func(Type)
	reach = func(t Type) {
		if t = t.named(); t == (Type{}) || reached[t] {
			return
		}
		reached[t] = true
		for _, f := range drawFields(e.byType[t], in) {
			for _, r := range refFields(f) {
				reach(r.Ref)
			}
		}
	}
	for i := range e.gen.endpoints {
		reach(e.gen.endpoints[i].Request)
	}
	primaryIn := func(t Type) bool { return in.used[t][dirRequest] && !in.used[t][dirResponse] }
	apart := map[Type]bool{}
	for changed := true; changed; {
		changed = false
		for _, ti := range e.types {
			if t := ti.Type; reached[t] && !apart[t] && !primaryIn(t) && formsApart(ti, in, apart) {
				apart[t], changed = true, true
			}
		}
	}
	e.draws = &draws{request: map[Type]string{}}
	for _, ti := range e.types {
		primary := form{ti: ti, name: ti.Name, entry: ti.Name}
		if primaryIn(ti.Type) {
			primary.in = in
		}
		e.draws.model = append(e.draws.model, primary)
		if apart[ti.Type] {
			name := tsUnknown
			if in.used[ti.Type][dirRequest] {
				name = in.name(ti.Type)
			}
			key := ti.Name + ".request"
			e.draws.request[ti.Type] = key
			e.draws.model = append(e.draws.model, form{ti: ti, in: in, name: name, entry: key})
		}
	}
	// The types are sorted by TS name only after every check has run.
	slices.SortFunc(e.draws.model, func(a, b form) int { return cmp.Compare(a.entry, b.entry) })
	if !e.gen.o.arbitraries {
		return nil
	}
	var errs []error
	for _, ti := range e.types {
		if !reached[ti.Type] {
			continue
		}
		if ti.Union != nil {
			for i := range ti.Union.cases {
				uc := &ti.Union.cases[i]
				for _, name := range slices.Sorted(maps.Keys(uc.undrawn)) {
					errs = append(errs, fmt.Errorf("wiregen: union %s: case %q member %q has no request draw: %s", goName(ti.Type), uc.value, name, uc.undrawn[name]))
				}
			}
		}
		if !in.used[ti.Type][dirRequest] {
			for _, why := range ti.inRefusals(goName(ti.Type)) {
				errs = append(errs, errors.New("wiregen: "+why+" through a union's case member"))
			}
		}
	}
	return errors.Join(errs...)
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

// formsApart reports whether ti's request draws differ from its answer's at
// some position its arbitrary draws, given the types in apart: a struct's
// field, a named map's value, a union case's field.
func formsApart(ti *typeInfo, in *inputs, apart map[Type]bool) bool {
	switch {
	case ti.Map != nil:
		return drawApart(ti.Map.Elem, ti.Map.Elem, in, true, apart)
	case ti.Union != nil:
		for i := range ti.Union.cases {
			uc := &ti.Union.cases[i]
			answer, request := caseDraws(ti, uc, nil), caseDraws(ti, uc, in)
			for j := range answer {
				if drawApart(answer[j], request[j], in, false, apart) {
					return true
				}
			}
		}
		return false
	}
	for i := range ti.Fields {
		if drawApart(&ti.Fields[i], &ti.Fields[i], in, false, apart) {
			return true
		}
	}
	return false
}

// drawApart reports whether answer copy a and request copy r of one field
// draw apart, as a member or, with elem, a collection element: by presence,
// null, a raw member's null or its case member's plan, or a reference to a
// type in apart.
func drawApart(a, r *fieldInfo, in *inputs, elem bool, apart map[Type]bool) bool {
	switch {
	case !elem && a.mayOmit(nil) != r.mayOmit(in), a.mayBeNull(nil, elem) != r.mayBeNull(in, elem):
		return true
	case a.Kind == kindRaw:
		return r.Kind != kindRaw || !elem && a.rawNull(nil) != r.rawNull(in)
	case a.Kind == kindStruct || a.mapRef():
		return apart[a.Ref]
	case a.Kind == kindSlice || a.Kind == kindMap:
		return drawApart(a.Elem, r.Elem, in, true, apart)
	}
	return false
}

// drawFields are the fields form in's arbitrary of ti draws: a struct's
// fields, a named map's, or every case's (caseDraws).
func drawFields(ti *typeInfo, in *inputs) []*fieldInfo {
	switch {
	case ti.Map != nil:
		return []*fieldInfo{ti.Map}
	case ti.Union != nil:
		var out []*fieldInfo
		for i := range ti.Union.cases {
			out = append(out, caseDraws(ti, &ti.Union.cases[i], in)...)
		}
		return out
	}
	out := make([]*fieldInfo, 0, len(ti.Fields))
	for i := range ti.Fields {
		out = append(out, &ti.Fields[i])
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
