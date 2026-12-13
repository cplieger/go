package wiregen

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
)

// Union declares Type, a registered struct, a union tagged by its Tag field,
// named by wire name. The TS type is a discriminated union, the decoder
// refuses a field another case owns, and OpenAPI gets a oneOf with a
// discriminator whose cases admit no other property. Type answers Cases()
// (tag string, cases map[string]reflect.Type) on the value receiver, as
// httpwire's binder reads it, and Generate refuses a Union that disagrees
// with it.
type Union struct {
	// Cases maps each tag value to the wire names of the other fields that
	// case allows, each keeping its own presence rule unless Required lists it.
	Cases map[string][]string
	// PayloadTypes maps every Cases key to the struct or named map Payload
	// decodes as in that case, joining the registry's types; zero: no payload.
	PayloadTypes map[string]Type
	// Required maps a Cases key to the fields that case always sends, the
	// payload included: the TS member drops `?`, OpenAPI requires it, and the
	// decoder refuses it absent or null. A non-payload json.RawMessage keeps
	// null as data, so only its presence is checked. The server must write it; the tag, a field every
	// case sends non-null, or one the case lacks is refused.
	Required map[string][]string
	Type     Type
	Tag      string
	// Payload, when set, names a json.RawMessage field of Type, listed in no
	// case, that each case with a payload type decodes as that type, keeping
	// its omit options, and the other cases refuse. Its bytes can be null, so
	// it is a pointer field: optional with an omit option, null read as
	// absent; required and nullable with none; not null if Required lists it.
	Payload string
}

// unionInfo is one resolved Union: its tag's and payload's wire names and
// its cases in emission order.
type unionInfo struct {
	tag     string
	payload string // "" when the union types no payload
	cases   []unionCase
	// end indexes the case a depth-capped arbitrary draws first, one whose
	// required fields reach no type that cannot end (rankEnds).
	end int
}

// unionCase is one tag value and the non-tag fields it allows, in field
// order. payload is the payload field as this case types it, nil when the
// case carries none; required holds the case's copies of the other fields
// Required lists for it.
type unionCase struct {
	payload  *fieldInfo
	required map[string]*fieldInfo
	value    string
	fields   []string
}

// resolveUnions attaches each registered Union to its type, reporting every
// union that does not fit its type.
func (e *astEngine) resolveUnions() error {
	var errs []error
	for _, u := range e.gen.Unions {
		ti := e.byName[u.Type.Name]
		if ti.Map != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s: a union type is a struct, not a map", e.gen.goName(u.Type)))
			continue
		}
		if ti.Union != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s is declared twice", e.gen.goName(u.Type)))
			continue
		}
		ui, err := e.resolveUnion(&u, ti)
		if err == nil {
			err = e.gen.checkCases(&u)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s: %w", e.gen.goName(u.Type), err))
			continue
		}
		ti.Union = ui
	}
	return errors.Join(errs...)
}

// resolveUnion checks u against ti's fields and orders its cases: by the tag
// enum's declaration order, else by value.
func (e *astEngine) resolveUnion(u *Union, ti *typeInfo) (*unionInfo, error) {
	values, err := e.caseValues(u, ti)
	if err != nil {
		return nil, err
	}
	raw, err := payloadField(u, ti, values)
	if err != nil {
		return nil, err
	}
	ui := &unionInfo{tag: u.Tag, payload: u.Payload}
	covered, err := e.resolveCases(u, ti, values, raw, ui)
	if err != nil {
		return nil, err
	}
	for i := range ti.Fields {
		f := &ti.Fields[i]
		if !covered[f.WireName] {
			return nil, fmt.Errorf("field %q is in no case, so it can never be sent", f.WireName)
		}
		if f.WireName != u.Tag && !f.Omittable && !ui.inEveryCase(f.WireName) {
			return nil, fmt.Errorf("field %q is not in every case, but encoding/json writes it in every case; tag it omitempty or omitzero", f.WireName)
		}
	}
	if err := ui.checkRequired(u, ti); err != nil {
		return nil, err
	}
	ui.require(u, ti)
	return ui, nil
}

// checkRequired checks u.Required against ui's cases before any is applied,
// so one case's entry never makes another's look redundant.
func (ui *unionInfo) checkRequired(u *Union, ti *typeInfo) error {
	for _, v := range slices.Sorted(maps.Keys(u.Required)) {
		uc := ui.caseOf(v)
		if uc == nil {
			return fmt.Errorf("the Required key %q is no case", v)
		}
		seen := map[string]bool{}
		for _, name := range u.Required[v] {
			switch {
			case seen[name]:
				return fmt.Errorf("case %q requires %q twice", v, name)
			case ui.requiredInEveryCase(ti, name):
				return fmt.Errorf("case %q requires %q, which every case already sends, never null", v, name)
			case !slices.Contains(uc.fields, name):
				return fmt.Errorf("case %q requires %q, which the case does not carry", v, name)
			}
			seen[name] = true
		}
	}
	return nil
}

// require marks each field u.Required lists as required in its case, on a
// copy, so the other cases keep the field's own rule.
func (ui *unionInfo) require(u *Union, ti *typeInfo) {
	for v, names := range u.Required {
		uc := ui.caseOf(v)
		for _, name := range names {
			if name == ui.payload {
				uc.payload.CaseRequired = true
				continue
			}
			f := *ti.field(name)
			f.CaseRequired = true
			if uc.required == nil {
				uc.required = map[string]*fieldInfo{}
			}
			uc.required[name] = &f
		}
	}
}

func (ui *unionInfo) caseOf(value string) *unionCase {
	for i := range ui.cases {
		if ui.cases[i].value == value {
			return &ui.cases[i]
		}
	}
	return nil
}

// requiredInEveryCase reports whether every case carries name and its own
// rule already makes it present and not null, the tag included.
func (ui *unionInfo) requiredInEveryCase(ti *typeInfo, name string) bool {
	if name == ui.tag {
		return true
	}
	for i := range ui.cases {
		uc := &ui.cases[i]
		if !slices.Contains(uc.fields, name) {
			return false
		}
		f := ti.field(name)
		if name == ui.payload {
			f = uc.payload
		}
		if f.optional() || f.nullOut() {
			return false
		}
	}
	return true
}

// rankEnds checks every union has a finite value and sets its end case. A
// value ends when each required struct field's type does: a type ends in
// round n when every tie its value must hold ended in an earlier round, a
// union through its first case that does. Collections can be empty and
// optional fields absent, so only required struct ties count, and only a
// Required entry can close a cycle of them, since Go refuses a struct that
// holds itself by value.
func (e *astEngine) rankEnds() error {
	ended := map[string]bool{}
	for {
		var next []string
		for _, ti := range e.types {
			if !ended[ti.Name] && e.endsWith(ti, ended) {
				next = append(next, ti.Name)
			}
		}
		if len(next) == 0 {
			break
		}
		for _, name := range next {
			ended[name] = true
		}
	}
	var errs []error
	for _, u := range e.gen.Unions {
		if !ended[u.Type.Name] {
			errs = append(errs, fmt.Errorf("wiregen: union %s: every case requires a field no finite value fills", e.gen.goName(u.Type)))
		}
	}
	return errors.Join(errs...)
}

// endsWith reports whether ti's value can end given the types in ended,
// setting a union's end to its first case that can.
func (*astEngine) endsWith(ti *typeInfo, ended map[string]bool) bool {
	if ti.Union == nil {
		fields := make([]*fieldInfo, 0, len(ti.Fields))
		for i := range ti.Fields {
			fields = append(fields, &ti.Fields[i])
		}
		return tiesEnded(fields, ended)
	}
	for i := range ti.Union.cases {
		if tiesEnded(ti.caseFields(&ti.Union.cases[i]), ended) {
			ti.Union.end = i
			return true
		}
	}
	return false
}

// tiesEnded reports whether every required struct field of fields that
// cannot be null names a type in ended.
func tiesEnded(fields []*fieldInfo, ended map[string]bool) bool {
	for _, f := range fields {
		if f.Kind == kindStruct && !f.optional() && !f.nullable() && !ended[f.GoTypeName] {
			return false
		}
	}
	return true
}

// resolveCases resolves each case of u into ui, typing its payload, and
// returns the wire names some case covers.
func (e *astEngine) resolveCases(u *Union, ti *typeInfo, values []string, raw *fieldInfo, ui *unionInfo) (map[string]bool, error) {
	covered := map[string]bool{u.Tag: true}
	for _, v := range values {
		uc, err := resolveCase(u, ti, v)
		if err != nil {
			return nil, err
		}
		if pt := u.PayloadTypes[v]; pt != (Type{}) {
			uc.payload = e.typedPayload(raw, pt)
			uc.fields = withField(ti, uc.fields, u.Payload)
		}
		for _, name := range uc.fields {
			covered[name] = true
		}
		ui.cases = append(ui.cases, uc)
	}
	return covered, nil
}

// payloadField checks u's payload declaration against ti and the case
// values, returning the raw payload field, or nil when u types no payload.
func payloadField(u *Union, ti *typeInfo, values []string) (*fieldInfo, error) {
	if u.Payload == "" {
		if len(u.PayloadTypes) > 0 {
			return nil, errors.New("sets PayloadTypes without Payload")
		}
		return nil, nil
	}
	raw := ti.field(u.Payload)
	switch {
	case raw == nil:
		return nil, fmt.Errorf("payload %q is no field of the type", u.Payload)
	case raw.Kind != kindRaw:
		return nil, fmt.Errorf("payload %q must be a json.RawMessage field", u.Payload)
	}
	if keys := slices.Sorted(maps.Keys(u.PayloadTypes)); !slices.Equal(keys, slices.Sorted(slices.Values(values))) {
		return nil, fmt.Errorf("PayloadTypes keys %v must be exactly the Cases keys %v", keys, slices.Sorted(slices.Values(values)))
	}
	typed := false
	for _, v := range values {
		if slices.Contains(u.Cases[v], u.Payload) {
			return nil, fmt.Errorf("case %q lists the payload %q, which PayloadTypes places", v, u.Payload)
		}
		typed = typed || u.PayloadTypes[v] != (Type{})
	}
	if !typed {
		return nil, fmt.Errorf("no case has a payload type, so payload %q can never be sent", u.Payload)
	}
	return raw, nil
}

// typedPayload is raw as a field of registered type pt: the same wire name
// and omit options, with pt's shape, one more pointer level and RawNull.
func (e *astEngine) typedPayload(raw *fieldInfo, pt Type) *fieldInfo {
	f := *raw
	f.Kind, f.TSType, f.GoTypeName = kindStruct, pt.Name, pt.Name
	if ti := e.byName[pt.Name]; ti != nil && ti.Map != nil {
		// A registered named map is referenced as one, its Elem nil.
		f.Kind = kindMap
	}
	f.Elem, f.Bounds, f.Refusals, f.InRefusals = nil, nil, nil, nil
	// A json.RawMessage can be null twice over: encoding/json writes its nil
	// as null, which an omit option drops, and writes bytes holding null, such
	// as a request null decoded into it, which no omit option sees. The nil is
	// one more pointer level and the bytes are RawNull, so presence.go derives
	// null and absence as for any pointer, and null out whatever the options.
	f.Ptrs++
	f.RawNull = true
	return &f
}

// withField adds name to fields, a case's field list, keeping ti's field
// order.
func withField(ti *typeInfo, fields []string, name string) []string {
	out := make([]string, 0, len(fields)+1)
	for i := range ti.Fields {
		if n := ti.Fields[i].WireName; n == name || slices.Contains(fields, n) {
			out = append(out, n)
		}
	}
	return out
}

func (ui *unionInfo) inEveryCase(name string) bool {
	for i := range ui.cases {
		if !slices.Contains(ui.cases[i].fields, name) {
			return false
		}
	}
	return true
}

// caseValues checks u's tag field and returns its case values in emission
// order.
func (e *astEngine) caseValues(u *Union, ti *typeInfo) ([]string, error) {
	tag := ti.field(u.Tag)
	if tag == nil {
		return nil, fmt.Errorf("has no field %q to tag it", u.Tag)
	}
	if tag.optional() || tag.nullable() || (tag.Kind != kindString && tag.Kind != kindEnum) {
		return nil, fmt.Errorf("tag %q must be a required string or enum field that is never null", u.Tag)
	}
	if tag.Const != "" {
		return nil, fmt.Errorf("tag %q is pinned by a wiregen const, but a union's tag varies by case", u.Tag)
	}
	if len(u.Cases) == 0 {
		return nil, errors.New("declares no case")
	}
	values := slices.Sorted(maps.Keys(u.Cases))
	if tag.Kind != kindEnum {
		return values, nil
	}
	members := e.gen.enums[tag.GoTypeName].values
	if !slices.Equal(slices.Sorted(slices.Values(members)), values) {
		return nil, fmt.Errorf("cases %v must be exactly the members of tag enum %s, %v", values, tag.GoTypeName, members)
	}
	return members, nil
}

// resolveCase checks case v of u against ti and lists its fields in field
// order.
func resolveCase(u *Union, ti *typeInfo, v string) (unionCase, error) {
	if !isComponentNamePart(v) {
		return unionCase{}, fmt.Errorf("case %q must be letters, digits, '.', '-' or '_', since it names an OpenAPI component", v)
	}
	allowed := map[string]bool{}
	for _, name := range u.Cases[v] {
		switch {
		case name == u.Tag:
			return unionCase{}, fmt.Errorf("case %q lists the tag %q", v, name)
		case ti.field(name) == nil:
			return unionCase{}, fmt.Errorf("case %q lists %q, which is no field of the type", v, name)
		case allowed[name]:
			return unionCase{}, fmt.Errorf("case %q lists %q twice", v, name)
		}
		allowed[name] = true
	}
	uc := unionCase{value: v}
	for i := range ti.Fields {
		if allowed[ti.Fields[i].WireName] {
			uc.fields = append(uc.fields, ti.Fields[i].WireName)
		}
	}
	return uc, nil
}

// field returns ti's field of wire name name, or nil.
func (ti *typeInfo) field(name string) *fieldInfo {
	for i := range ti.Fields {
		if ti.Fields[i].WireName == name {
			return &ti.Fields[i]
		}
	}
	return nil
}

// caseFields returns ti's fields uc allows, the tag first, the payload as uc
// types it and a field uc requires as its copy.
func (ti *typeInfo) caseFields(uc *unionCase) []*fieldInfo {
	out := make([]*fieldInfo, 0, 1+len(uc.fields))
	out = append(out, ti.field(ti.Union.tag))
	for _, name := range uc.fields {
		switch {
		case name == ti.Union.payload:
			out = append(out, uc.payload)
		case uc.required[name] != nil:
			out = append(out, uc.required[name])
		default:
			out = append(out, ti.field(name))
		}
	}
	return out
}

// graphFields returns every field a walk of the type graph follows from ti:
// its own, then each case's typed payload, whose type its raw field hides.
func (ti *typeInfo) graphFields() []*fieldInfo {
	out := make([]*fieldInfo, 0, len(ti.Fields)+1)
	for i := range ti.Fields {
		out = append(out, &ti.Fields[i])
	}
	if ti.Map != nil {
		out = append(out, ti.Map)
	}
	if ti.Union != nil {
		for i := range ti.Union.cases {
			if p := ti.Union.cases[i].payload; p != nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// isComponentNamePart reports whether s may appear in an OpenAPI component
// name (https://spec.openapis.org/oas/v3.1.0#components-object).
func isComponentNamePart(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !isAlnum(c) && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// writeUnionCases writes ti's cases, its tag a literal, in the request form
// in names, or the response form when in is nil. Each case is a multi-line
// object type in prettier's layout: tsc and typedoc attach no JSDoc written
// inside a one-line object type, and a case that is multi-line whether
// documented or not changes only its doc lines when a field gains a doc.
func writeUnionCases(w *strings.Builder, ti *typeInfo, in *inputs) {
	for i := range ti.Union.cases {
		uc := &ti.Union.cases[i]
		fields := ti.caseFields(uc)
		tag := *fields[0]
		tag.TSType = "\"" + tsStringLiteral(uc.value) + "\""
		fields[0] = &tag
		w.WriteString("\n  | {\n")
		for _, f := range fields {
			emitInterfaceField(w, f, "      ", in)
		}
		w.WriteString("    }")
	}
}

func (g *generator) emitUnionDecoder(w *strings.Builder, ti *typeInfo, used *usedIdents) {
	tn := ti.Name
	path := "$." + pathName(tn)
	used.helper("asObject")
	used.helper("reqOneOf")
	used.typeRef(tn)
	tagLit := "\"" + tsStringLiteral(ti.Union.tag) + "\""
	values := make([]string, 0, len(ti.Union.cases))
	for _, uc := range ti.Union.cases {
		values = append(values, "\""+tsStringLiteral(uc.value)+"\"")
	}
	w.WriteString("export const " + decoderName(ti.Name) + ": Decoder<" + tn + "> = (v) => {\n")
	w.WriteString("  const o = asObject(v, \"" + path + "\");\n")
	w.WriteString("  const tag = reqOneOf(o, " + tagLit + ", [" + strings.Join(values, ", ") + "] as const, \"" + path + "\");\n")
	w.WriteString("  switch (tag) {\n")
	for i := range ti.Union.cases {
		uc := &ti.Union.cases[i]
		lit := "\"" + tsStringLiteral(uc.value) + "\""
		// The case reads only its own fields: an answer is open, so another
		// case's member a newer server added is dropped, never refused.
		var body strings.Builder
		outType := "globalThis.Extract<" + tn + ", { " + tsPropName(ti.Union.tag) + ": " + lit + " }>"
		g.emitFieldDecodes(&body, outType, tsLiteralKey(ti.Union.tag)+": tag", ti.caseFields(uc)[1:], path, used)
		w.WriteString("    case " + lit + ": {\n")
		for line := range strings.SplitSeq(strings.TrimSuffix(body.String(), "\n"), "\n") {
			w.WriteString("    " + line + "\n")
		}
		w.WriteString("    }\n")
	}
	w.WriteString("    default:\n")
	// A double-quoted literal, not a template: path and the tag are escaped
	// for double quotes only, so a backtick or "${" in an override stays data.
	w.WriteString("      throw new globalThis.TypeError(\"" + path + ": unknown " + tsStringLiteral(ti.Union.tag) + " \" + globalThis.String(tag as unknown));\n")
	w.WriteString("  }\n")
	w.WriteString("};\n\n")
}

// arbForUnion renders a union's arbitrary: a draw from any case, the tag
// fixed to the case's value. A union that can reach itself is depth-capped
// like a recursive struct, its end case's leaf first, since fast-check's
// oneof draws only its first arbitrary at maxDepth
// (https://fast-check.dev/docs/core-blocks/arbitraries/combiners/any/#oneof).
func (g *generator) arbForUnion(ti *typeInfo, recursive func(*fieldInfo) bool) string {
	render := func(indent string, rec func(*fieldInfo) bool) []string {
		out := make([]string, 0, len(ti.Union.cases))
		for i := range ti.Union.cases {
			uc := &ti.Union.cases[i]
			fixed := map[string]string{ti.Union.tag: "fc.constant(\"" + tsStringLiteral(uc.value) + "\" as const)"}
			out = append(out, g.arbRecord(ti.caseFields(uc), indent, rec, fixed))
		}
		return out
	}
	if recursive == nil {
		return "fc.oneof(\n    " + strings.Join(render("    ", nil), ",\n    ") + ",\n  )"
	}
	leaves := render("    ", recursive)
	end := ti.Union.end
	leaves = append(append([]string{leaves[end]}, leaves[:end]...), leaves[end+1:]...)
	full := render("    ", nil)
	return "fc.oneof(\n    " + arbRecursionCap + ",\n    " + strings.Join(append(leaves, full...), ",\n    ") + ",\n  )"
}

// checkCases holds u to its type's Cases() (tag string, cases
// map[string]reflect.Type), the one source httpwire's binder reads: the
// same tag, the same case values, each case's fields its struct's JSON
// members besides the payload, and each payload type the type of that
// struct's payload member.
func (g *generator) checkCases(u *Union) error {
	if u.Type.rt == nil {
		return errors.New("its Type names no Go type to call Cases on; name it with TypeRef or TypeOf")
	}
	m, ok := valueMethod[interface {
		Cases() (string, map[string]reflect.Type)
	}](u.Type.rt)
	if !ok {
		return errors.New("has no Cases() (tag string, cases map[string]reflect.Type) on the value receiver, which httpwire's binder reads")
	}
	tag, cases := m.Cases()
	if tag != u.Tag {
		return fmt.Errorf("its Tag is %q, but its Cases names the tag %q", u.Tag, tag)
	}
	want, got := slices.Sorted(maps.Keys(u.Cases)), slices.Sorted(maps.Keys(cases))
	if !slices.Equal(want, got) {
		return fmt.Errorf("its Union lists the cases %v, but its Cases method lists %v", want, got)
	}
	for _, v := range want {
		if err := g.checkCase(u, v, cases[v]); err != nil {
			return err
		}
	}
	return nil
}

// checkCase holds case v of u to ct, the struct its type's Cases names:
// the same member names besides the payload, each member present as the
// union type's is (its omit option and pointer depth) unless u.Required
// lists it for v, which ct must then require, and the payload member typed
// as u.PayloadTypes gives it.
func (g *generator) checkCase(u *Union, v string, ct reflect.Type) error {
	if ct == nil || ct.Kind() != reflect.Struct {
		return fmt.Errorf("case %q is %v in its Cases method, which is no struct", v, ct)
	}
	members := jsonMembers(ct)
	payload, carries := members[u.Payload]
	if u.Payload != "" {
		delete(members, u.Payload)
	}
	names := slices.Sorted(maps.Keys(members))
	if listed := slices.Sorted(slices.Values(u.Cases[v])); !slices.Equal(listed, names) {
		return fmt.Errorf("case %q lists %v, but %v has the members %v besides the tag and payload", v, listed, ct, names)
	}
	if err := checkPresence(u, v, ct, members, payload, carries); err != nil {
		return err
	}
	pt := u.PayloadTypes[v].named()
	switch {
	case u.Payload == "":
	case pt == (Type{}) && carries:
		return fmt.Errorf("case %q has no PayloadTypes entry, but %v carries the payload %q", v, ct, u.Payload)
	case pt != (Type{}) && !carries:
		return fmt.Errorf("case %q has the payload type %s, but %v carries no %q", v, pt.Name, ct, u.Payload)
	case pt != (Type{}) && !g.samePayload(TypeOf(payload.t), u.PayloadTypes[v]):
		return fmt.Errorf("case %q has the payload type %s, but %v carries %q as %v", v, pt.Name, ct, u.Payload, payload.t)
	}
	return nil
}

// checkPresence holds each of case v's members to the presence httpwire's
// binder reads from ct: a member u.Required lists for v is required there,
// with no omit option and no pointer, and any other is present as the
// union type's member of that name is.
func checkPresence(u *Union, v string, ct reflect.Type, members map[string]caseMember, payload caseMember, carries bool) error {
	own := jsonMembers(u.Type.rt)
	required := u.Required[v]
	if carries && slices.Contains(required, u.Payload) && !payload.required() {
		return fmt.Errorf("case %q requires %q, but %v leaves it optional", v, u.Payload, ct)
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		m, o := members[name], own[name]
		switch {
		case slices.Contains(required, name):
			if !m.required() {
				return fmt.Errorf("case %q requires %q, but %v leaves it optional", v, name, ct)
			}
		case m.omit != o.omit:
			return fmt.Errorf("case %q member %q is %s in %v but %s in %v", v, name, o.presence(), u.Type.rt, m.presence(), ct)
		case pointerDepth(m.t) != pointerDepth(o.t):
			return fmt.Errorf("case %q member %q is %v in %v but %v in %v", v, name, o.t, u.Type.rt, m.t, ct)
		}
	}
	return nil
}

// caseMember is a JSON member encoding/json reads from a struct: its
// field's type and whether an omit option lets it be left out.
type caseMember struct {
	t    reflect.Type
	omit bool
}

// required reports whether httpwire's binder refuses m absent: no omit
// option and no pointer.
func (m caseMember) required() bool { return !m.omit && m.t.Kind() != reflect.Pointer }

func (m caseMember) presence() string {
	if m.omit {
		return "optional"
	}
	return "required"
}

func pointerDepth(t reflect.Type) int {
	n := 0
	for ; t.Kind() == reflect.Pointer; t = t.Elem() {
		n++
	}
	return n
}

// samePayload reports whether a case struct's payload member type got is
// want: by Go type when want carries one, else by package and TS name, which
// Generate renamed want to.
func (g *generator) samePayload(got, want Type) bool {
	if want.rt != nil {
		return got.rt == want.rt
	}
	sp, err := spellingOfType(got)
	return err == nil && sp.pkg == want.PkgPath && g.nameOf(&sp) == want.Name
}

// jsonMembers maps each JSON member encoding/json reads from struct t to
// its field's type: a shallower field hides a deeper one, and of two at one
// depth only a sole tagged one stays.
func jsonMembers(t reflect.Type) map[string]caseMember {
	out := map[string]caseMember{}
	decided, visited := map[string]bool{}, map[reflect.Type]bool{}
	for level := []reflect.Type{t}; len(level) > 0; {
		found, next := levelMembers(level, visited)
		for name, cs := range found {
			if decided[name] {
				continue
			}
			decided[name] = true
			if m, ok := dominantMember(cs); ok {
				out[name] = m
			}
		}
		level = next
	}
	return out
}

// memberCandidate is a field naming a JSON member at one embedding depth.
type memberCandidate struct {
	m      caseMember
	tagged bool
}

// levelMembers is the members one depth's structs name, and the structs
// they embed untagged, the next depth; a struct an earlier depth read is
// read again at none, as encoding/json reads it.
func levelMembers(level []reflect.Type, visited map[reflect.Type]bool) (map[string][]memberCandidate, []reflect.Type) {
	found := map[string][]memberCandidate{}
	var next []reflect.Type
	for _, lt := range level {
		if visited[lt] {
			continue
		}
		visited[lt] = true
		for f := range lt.Fields() {
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if embed, ok := promotedStruct(&f, name); ok {
				next = append(next, embed)
			} else if f.IsExported() {
				key := cmp.Or(name, f.Name)
				found[key] = append(found[key], memberCandidate{caseMember{f.Type, omits(opts)}, name != ""})
			}
		}
	}
	return found, next
}

// promotedStruct is the struct an untagged embedded field f promotes its
// members from, through one pointer at most.
func promotedStruct(f *reflect.StructField, name string) (reflect.Type, bool) {
	ft := f.Type
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	return ft, f.Anonymous && name == "" && ft.Kind() == reflect.Struct
}

// omits reports whether a json tag's options let encoding/json leave the
// member out.
func omits(opts string) bool {
	return slices.ContainsFunc(strings.Split(opts, ","), func(o string) bool { return o == "omitempty" || o == "omitzero" })
}

// dominantMember is the field encoding/json keeps of one depth's
// candidates for a name: the only one, or the only tagged one.
func dominantMember(cs []memberCandidate) (caseMember, bool) {
	if len(cs) == 1 {
		return cs[0].m, true
	}
	var tagged []memberCandidate
	for _, c := range cs {
		if c.tagged {
			tagged = append(tagged, c)
		}
	}
	if len(tagged) == 1 {
		return tagged[0].m, true
	}
	return caseMember{}, false
}

// valueMethod answers t's methods of interface I, every one taking no
// argument, when the zero value of t answers them, as httpwire's binder
// reads them: never for a pointer t, nor for a method reached through an
// embedded pointer or interface, which the zero value holds nil.
func valueMethod[I any](t reflect.Type) (I, bool) {
	var zero I
	if t.Kind() == reflect.Pointer {
		return zero, false
	}
	m, ok := reflect.TypeAssert[I](reflect.Zero(t))
	if !ok {
		return zero, false
	}
	if !embedsIndirect(t) {
		return m, true
	}
	for want := range reflect.TypeFor[I]().Methods() {
		if !byValue(t, want.Name) {
			return zero, false
		}
	}
	return m, true
}

// embedsIndirect reports whether struct t embeds a pointer or an interface,
// directly or through embedded structs; without one, every method t's value
// has is reached through values.
func embedsIndirect(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		if !f.Anonymous {
			continue
		}
		if k := f.Type.Kind(); k == reflect.Pointer || k == reflect.Interface || embedsIndirect(f.Type) {
			return true
		}
	}
	return false
}

// byValue reports whether t's method name, which t's value has, is reached
// through embedded values only. Under the Go spec's selector rule the
// shallowest depth declaring the method wins, and reflect leaves out a
// method two embeddings declare at that depth, so the first declaration
// found walking by depth is the one t's value calls.
func byValue(t reflect.Type, name string) bool {
	level := []embedding{{t, true}}
	seen := map[reflect.Type]bool{}
	for len(level) > 0 {
		var next []embedding
		for _, e := range level {
			if ownsMethod(e.t, name) {
				return e.value
			}
			if e.t.Kind() == reflect.Struct && !seen[e.t] {
				seen[e.t] = true
				next = append(next, e.embedded()...)
			}
		}
		level = next
	}
	return false
}

// embedding is a type byValue reaches from the type it walks.
type embedding struct {
	t     reflect.Type
	value bool // every embedding from the walked type down to t is a value
}

// embedded answers the types struct e.t embeds, one depth down, each under
// its pointer.
func (e embedding) embedded() []embedding {
	var out []embedding
	for f := range e.t.Fields() {
		if !f.Anonymous {
			continue
		}
		ft, value := f.Type, e.value && f.Type.Kind() != reflect.Interface
		if ft.Kind() == reflect.Pointer {
			ft, value = ft.Elem(), false
		}
		out = append(out, embedding{ft, value})
	}
	return out
}

// ownsMethod reports whether t itself, not a type it embeds, holds method
// name. Reflect lists a struct's promoted methods beside its own; the
// function of a promoted one is a wrapper the compiler writes, which the
// runtime places in the file "<autogenerated>".
func ownsMethod(t reflect.Type, name string) bool {
	switch t.Kind() {
	case reflect.Interface:
		_, ok := t.MethodByName(name)
		return ok
	case reflect.Struct:
	default:
		_, ok := reflect.PointerTo(t).MethodByName(name)
		return ok
	}
	for _, rt := range []reflect.Type{t, reflect.PointerTo(t)} {
		m, ok := rt.MethodByName(name)
		if !ok {
			continue
		}
		f := runtime.FuncForPC(m.Func.Pointer())
		if file, _ := f.FileLine(f.Entry()); file != "<autogenerated>" {
			return true
		}
	}
	return false
}
