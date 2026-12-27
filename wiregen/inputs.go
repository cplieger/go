package wiregen

import "strings"

// inputs are the TS request forms of the types a request reaches: a member
// a request may leave out is optional, and a member or element it may send
// as null admits null (optionalIn, nullIn, nullElem), where the response
// form follows what encoding/json writes. A type whose request form differs
// is emitted again as <Name>Input when an answer also carries it, else in
// its request form under its own name. The OpenAPI components split by
// their own schemas (differingTypes).
type inputs struct {
	engine  *astEngine
	used    map[Type]map[direction]bool
	differs map[Type]bool
}

func newInputs(engine *astEngine) *inputs {
	in := &inputs{engine: engine, used: engine.usedDirections(), differs: map[Type]bool{}}
	for changed := true; changed; {
		changed = false
		for _, ti := range engine.types {
			if in.differs[ti.Type] || !in.used[ti.Type][dirRequest] {
				continue
			}
			if in.decl(ti, true) != in.decl(ti, false) {
				in.differs[ti.Type], changed = true, true
			}
		}
	}
	return in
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
	case f.Kind == kindEnum && in.engine.gen.enums[f.Ref].open:
		return listedName(f.RefName)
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

// form is one declaration of a registered type, or one arbitrary model
// entry (draws): the TS name it is written or annotated under, the entry,
// the request form's names, nil for the response form, and for an entry
// the fields its arbitrary draws (formFields).
type form struct {
	ti     *typeInfo
	in     *inputs
	name   string
	entry  string
	fields [][]*fieldInfo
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

// emitForms writes ti's declarations (forms).
func (in *inputs) emitForms(w *strings.Builder, ti *typeInfo) {
	for _, f := range in.forms(ti) {
		emitDecl(w, ti, f.name, f.in)
	}
}

// refName is the model entry of the struct or named map f names, in the
// form in names: its request entry in a request form where it has one
// (draws), else the entry under its TS name.
func refName(f *fieldInfo, in *inputs) string {
	if in != nil {
		if k, ok := in.engine.draws.request[f.Ref]; ok {
			return k
		}
	}
	return f.RefName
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
		if ti.Union.offers != nil && len(ti.Union.offers) == 0 {
			w.WriteString("export type " + name + " = never[];\n\n")
			return
		}
		open, end := "", ""
		if ti.Union.offers != nil {
			open, end = " (", "\n)[]"
		}
		w.WriteString("export type " + name + " =" + open)
		writeUnionCases(w, ti, in)
		w.WriteString(end + ";\n\n")
	default:
		w.WriteString("export interface " + name + " {\n")
		for i := range ti.Fields {
			emitInterfaceField(w, &ti.Fields[i], "  ", in)
		}
		w.WriteString("}\n\n")
	}
}
