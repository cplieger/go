package wiregen

import (
	"slices"
	"strings"
)

// inputs are the TS request forms of the types a request reaches: a member
// a request may leave out is optional, and a member or element it may send
// as null admits null (optionalIn, nullIn, nullElem), where the response
// form follows what encoding/json writes. A type whose request declaration
// differs (differs) is emitted again as <Name>Input when an answer also
// carries it, else in its request form under its own name. A type whose
// request draws differ (draws: its declaration, or a rule the TS text does
// not show) draws its request form from a model entry of its own (entries).
type inputs struct {
	engine  *astEngine
	used    map[Type]map[direction]bool
	differs map[Type]bool
	draws   map[Type]bool
}

func newInputs(engine *astEngine) *inputs {
	in := &inputs{engine: engine, used: engine.usedDirections(), differs: map[Type]bool{}, draws: map[Type]bool{}}
	for changed := true; changed; {
		changed = false
		for _, ti := range engine.types {
			switch t := ti.Type; {
			case in.differs[t] || !in.used[t][dirRequest]:
			case in.decl(ti, true) != in.decl(ti, false):
				in.differs[t], in.draws[t], changed = true, true, true
			case !in.draws[t] && in.drawsApart(ti):
				in.draws[t], changed = true, true
			}
		}
	}
	return in
}

// drawsApart reports whether ti's request draws differ from its answer's
// where their declarations agree: a raw pointer member, which a request
// sends non-null (rawNull), a raw member a case types (planCaseRaws), or a
// type it holds whose request draws differ.
func (in *inputs) drawsApart(ti *typeInfo) bool {
	if ti.Union != nil && slices.ContainsFunc(ti.Union.cases, func(uc unionCase) bool { return len(uc.rawIn) > 0 }) {
		return true
	}
	for _, f := range ti.graphFields() {
		if f.Kind == kindRaw && !f.rawNull(in, false) || refsAny(f, in.draws) {
			return true
		}
	}
	return false
}

// entry is the model entry a request draws registered type wt from:
// <name>Input where its request draws differ and an answer also carries it.
func (in *inputs) entry(wt Type) string {
	name := in.engine.gen.names[wt]
	if in.draws[wt] && in.used[wt][dirResponse] {
		return inputName(name)
	}
	return name
}

// renamed reports whether type wt's request form is emitted as
// <name>Input beside its response form.
func (in *inputs) renamed(wt Type) bool {
	return in.differs[wt] && in.used[wt][dirResponse]
}

// name is the TS type a request sends for registered type wt.
func (in *inputs) name(wt Type) string {
	name := in.engine.gen.names[wt]
	if in.renamed(wt) {
		return inputName(name)
	}
	return name
}

func inputName(name string) string { return name + "Input" }

// decoded reports whether type wt gets a decoder: an answer, the error
// envelope among them, carries it.
func (e *astEngine) decoded(wt Type) bool {
	return wt == e.gen.errorEnvelope.named() || e.requestForms().used[wt][dirResponse]
}

// bodyType is the TS type of a request body of registered type wt; a
// named map body may be null, which encoding/json decodes to a nil map.
func (in *inputs) bodyType(wt Type) string {
	if ti := in.engine.byType[wt]; ti != nil && ti.Map != nil {
		return in.name(wt) + " | null"
	}
	return in.name(wt)
}

// tsType is f's TS type in a request, without its own null.
func (in *inputs) tsType(f *fieldInfo) string {
	switch {
	case f.Kind == kindStruct || f.mapRef():
		return in.name(f.Ref)
	case f.Kind == kindSlice:
		ts := in.elem(f.Elem)
		if strings.HasSuffix(ts, " | null") {
			ts = "(" + ts + ")"
		}
		return ts + "[]"
	case f.Kind == kindMap:
		return "{ [key: string]: " + in.elem(f.Elem) + " }"
	}
	return f.TSType
}

// member is f's TS type in a request as a member.
func (in *inputs) member(f *fieldInfo) string {
	if f.nullIn() && !f.refusesNull() {
		return in.tsType(f) + " | null"
	}
	return in.tsType(f)
}

// elem is f's TS type in a request as a collection element.
func (in *inputs) elem(f *fieldInfo) string {
	if f.nullElem() && !f.refusesNull() {
		return in.tsType(f) + " | null"
	}
	return in.tsType(f)
}

// decl is ti's declaration body in its request form, or its response form
// when request is false.
func (in *inputs) decl(ti *typeInfo, request bool) string {
	var w strings.Builder
	form := in
	if !request {
		form = nil
	}
	switch {
	case ti.Map != nil && request:
		w.WriteString(in.tsType(ti.Map))
	case ti.Map != nil:
		w.WriteString(ti.Map.TSType)
	case ti.Union != nil:
		writeUnionCases(&w, ti, form)
	default:
		for i := range ti.Fields {
			emitInterfaceField(&w, &ti.Fields[i], "  ", form)
		}
	}
	return w.String()
}

// form is one declaration of a registered type: the TS name it is written
// under, the arbitrary model's entry it draws as, and the request form's
// names, nil for the response form.
type form struct {
	ti    *typeInfo
	in    *inputs
	name  string
	entry string
}

// forms lists ti's declarations: its response form, then its request form
// as <Name>Input when that differs; a type only a request carries is
// written in its request form alone.
func (in *inputs) forms(ti *typeInfo) []form {
	switch {
	case in.renamed(ti.Type):
		return []form{{ti: ti, name: ti.Name}, {ti: ti, in: in, name: inputName(ti.Name)}}
	case in.differs[ti.Type]:
		return []form{{ti: ti, in: in, name: ti.Name}}
	}
	return []form{{ti: ti, name: ti.Name}}
}

// entries lists ti's arbitrary model entries: its response form, then its
// request form as <Name>Input where its request draws differ (draws), each
// under the TS name it draws; a type only a request carries draws and ranks
// its request form under its own name.
func (in *inputs) entries(ti *typeInfo) []form {
	used := in.used[ti.Type]
	switch {
	case in.draws[ti.Type] && used[dirResponse]:
		return []form{{ti: ti, name: ti.Name, entry: ti.Name}, {ti: ti, in: in, name: in.name(ti.Type), entry: inputName(ti.Name)}}
	case used[dirRequest] && !used[dirResponse]:
		return []form{{ti: ti, in: in, name: ti.Name, entry: ti.Name}}
	}
	return []form{{ti: ti, name: ti.Name, entry: ti.Name}}
}

// allForms lists every planned type's model entries (entries), in type
// order.
func (e *astEngine) allForms() []form {
	out := make([]form, 0, len(e.types))
	for _, ti := range e.types {
		out = append(out, e.requestForms().entries(ti)...)
	}
	return out
}

// emitForms writes ti's declarations (forms).
func (in *inputs) emitForms(w *strings.Builder, ti *typeInfo) {
	for _, f := range in.forms(ti) {
		emitDecl(w, ti, f.name, f.in)
	}
}

// refName is the model entry of the struct or named map f names, in the
// form in names: the request form's when in is set (entry).
func refName(f *fieldInfo, in *inputs) string {
	if in == nil {
		return f.RefName
	}
	return in.entry(f.Ref)
}

// tsIn is f's TS type without its own null, in the form in names.
func tsIn(f *fieldInfo, in *inputs) string {
	if in == nil {
		return f.TSType
	}
	return in.tsType(f)
}

// emitDecl writes ti's declaration under name in the form in names: the
// response form when in is nil.
func emitDecl(w *strings.Builder, ti *typeInfo, name string, in *inputs) {
	w.WriteString(ti.Doc)
	switch {
	case ti.Map != nil && in != nil:
		w.WriteString("export type " + name + " = " + in.tsType(ti.Map) + ";\n\n")
	case ti.Map != nil:
		w.WriteString("export type " + name + " = " + ti.Map.TSType + ";\n\n")
	case ti.Union != nil:
		w.WriteString("export type " + name + " =")
		writeUnionCases(w, ti, in)
		w.WriteString(";\n\n")
	default:
		w.WriteString("export interface " + name + " {\n")
		for i := range ti.Fields {
			emitInterfaceField(w, &ti.Fields[i], "  ", in)
		}
		w.WriteString("}\n\n")
	}
}
