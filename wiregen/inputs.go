package wiregen

import "strings"

// inputs are the TS request forms of the types a request reaches: a member
// a request may leave out is optional, and a member or element it may send
// as null admits null (optionalIn, nullIn, nullElem), where the response
// form follows what encoding/json writes. A type whose request form differs
// is emitted again as <Name>Input when an answer also carries it, else in
// its request form under its own name, as the OpenAPI components are named.
type inputs struct {
	engine  *astEngine
	used    map[string]map[direction]bool
	differs map[string]bool
}

func newInputs(engine *astEngine) *inputs {
	in := &inputs{engine: engine, used: engine.usedDirections(), differs: map[string]bool{}}
	for changed := true; changed; {
		changed = false
		for _, ti := range engine.types {
			if in.differs[ti.Name] || !in.used[ti.Name][dirRequest] {
				continue
			}
			if in.decl(ti, true) != in.decl(ti, false) {
				in.differs[ti.Name], changed = true, true
			}
		}
	}
	return in
}

// renamed reports whether type name's request form is emitted as
// <name>Input beside its response form.
func (in *inputs) renamed(name string) bool {
	return in.differs[name] && in.used[name][dirResponse]
}

// name is the TS type a request sends for registered type name.
func (in *inputs) name(name string) string {
	if in.renamed(name) {
		return inputName(name)
	}
	return name
}

func inputName(name string) string { return name + "Input" }

// decoded reports whether type name gets a decoder: an answer, the error
// envelope among them, carries it.
func (e *astEngine) decoded(name string) bool {
	return name == e.gen.errorEnvelope.Name || e.requestForms().used[name][dirResponse]
}

// bodyType is the TS type of a request body of registered type name; a
// named map body may be null, which encoding/json decodes to a nil map.
func (in *inputs) bodyType(name string) string {
	if ti := in.engine.byName[name]; ti != nil && ti.Map != nil {
		return in.name(name) + " | null"
	}
	return in.name(name)
}

// tsType is f's TS type in a request, without its own null.
func (in *inputs) tsType(f *fieldInfo) string {
	switch {
	case f.Kind == kindStruct || f.mapRef():
		return in.name(f.GoTypeName)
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

// emitForms writes ti's declarations: its response form, then its request
// form as <Name>Input when that differs; a type only a request carries is
// written in its request form alone.
func (in *inputs) emitForms(w *strings.Builder, ti *typeInfo) {
	switch {
	case in.renamed(ti.Name):
		emitDecl(w, ti, ti.Name, nil)
		emitDecl(w, ti, inputName(ti.Name), in)
	case in.differs[ti.Name]:
		emitDecl(w, ti, ti.Name, in)
	default:
		emitDecl(w, ti, ti.Name, nil)
	}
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
