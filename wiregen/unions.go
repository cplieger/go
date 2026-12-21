package wiregen

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// Union declares Type, a registered struct, a union tagged by its Tag field,
// named by wire name. The TS type is a discriminated union, whose decoder
// drops a member only another case carries, and OpenAPI gets a oneOf with
// a discriminator over one component per case, closed in a request and
// open in a response. Type answers Cases()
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
	// case, that each case with a payload type decodes as that type, and the
	// other cases refuse. An answer writes the raw field, whose bytes can be
	// null: optional with an omit option, null read as absent; required and
	// nullable with none; not null if Required lists it. A request's case
	// sends it as its case struct's member reads it, by that member's
	// pointers and omit options.
	Payload string
}

// unionInfo is one resolved Union: its tag's and payload's wire names and
// its cases in emission order.
type unionInfo struct {
	tag     string
	payload string // "" when the union types no payload
	cases   []unionCase
}

// unionCase is one tag value and the non-tag fields it allows, in field
// order. payload is the payload field as this case types it in an answer,
// which writes the union's raw slot, and payloadIn as a request's case reads
// it, by the case struct's member; both nil when the case carries none.
// required holds the case's copies of the other fields Required lists for
// it, and of those they hold present (holdPresent).
type unionCase struct {
	payload   *fieldInfo
	payloadIn *fieldInfo
	required  map[string]*fieldInfo
	// rawIn holds a request's copies of the raw members the case types
	// (planCaseRaws).
	rawIn  map[string]*fieldInfo
	value  string
	fields []string
}

// resolveUnions attaches each registered Union to its type, recording it in
// e.unions, and reports every union that does not fit its type.
func (e *astEngine) resolveUnions() error {
	var errs []error
	for i := range e.gen.Unions {
		u := &e.gen.Unions[i]
		ti := e.byType[u.Type.named()]
		if ti.Map != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s: a union type is a struct, not a map", goName(u.Type)))
			continue
		}
		if ti.Union != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s is declared twice", goName(u.Type)))
			continue
		}
		ui, err := e.resolveUnion(u, ti)
		if err == nil {
			err = checkCases(u)
		}
		if err == nil {
			err = e.payloadSet(u)
		}
		if err == nil {
			ui.planRequestPayloads(u)
			e.planCaseRaws(u, ui, ti)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("wiregen: union %s: %w", goName(u.Type), err))
			continue
		}
		ti.Union = ui
		e.unions = append(e.unions, u)
	}
	return errors.Join(errs...)
}

// payloadSet says why a payload type of u holds a set where u holds the
// payload as raw JSON: httpwire's binder cannot sort a raw member's bytes
// or drop their repeats (its caseMemberProblem), so its request and answer
// walks refuse the declaration. The set is one the payload's planned values
// reach through fields, elements, map values and registered types, up to
// raw JSON.
func (e *astEngine) payloadSet(u *Union) error {
	for _, v := range slices.Sorted(maps.Keys(u.PayloadTypes)) {
		pt := u.PayloadTypes[v]
		if pt == (Type{}) {
			continue
		}
		if at := e.setAt(pt.named(), goName(pt), map[Type]bool{}); at != "" {
			return fmt.Errorf("case %q payload holds a set at %s, but the union holds its payload as raw JSON, whose bytes httpwire's binder neither sorts nor rids of repeats; drop Set from the payload's types", v, at)
		}
	}
	return nil
}

// setAt is the path, under at, of a set registered type wt's planned
// values reach, or "".
func (e *astEngine) setAt(wt Type, at string, seen map[Type]bool) string {
	ti := e.byType[wt]
	if ti == nil || seen[wt] {
		return ""
	}
	seen[wt] = true
	if ti.Map != nil {
		return e.fieldSetAt(ti.Map, at, seen)
	}
	for i := range ti.Fields {
		if p := e.fieldSetAt(&ti.Fields[i], at+"."+ti.Fields[i].GoName, seen); p != "" {
			return p
		}
	}
	return ""
}

// fieldSetAt is setAt for field fi at path at: fi itself, its element or
// map value, or the registered type it names.
func (e *astEngine) fieldSetAt(fi *fieldInfo, at string, seen map[Type]bool) string {
	switch {
	case fi.Bounds != nil && fi.Bounds.unique:
		return at
	case fi.Elem != nil:
		return e.fieldSetAt(fi.Elem, at+"[]", seen)
	case fi.Ref != (Type{}) && (fi.Kind == kindStruct || fi.Kind == kindMap):
		return e.setAt(fi.Ref, at, seen)
	}
	return ""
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
	ui.holdPresent(ti)
	return ui, nil
}

// holdPresent gives each case a copy, present in an answer, of every field
// promoted through embedded pointers a field the case requires holds
// non-nil: encoding/json writes such a field whenever its embeds are.
func (ui *unionInfo) holdPresent(ti *typeInfo) {
	for i := range ui.cases {
		uc := &ui.cases[i]
		held := map[string]bool{}
		for _, f := range uc.required {
			for _, p := range f.EmbedPtrs {
				held[p] = true
			}
		}
		for _, name := range uc.fields {
			f := ti.field(name)
			if len(held) == 0 || name == ui.payload || uc.required[name] != nil || !f.ViaEmbedPtr ||
				slices.ContainsFunc(f.EmbedPtrs, func(p string) bool { return !held[p] }) {
				continue
			}
			c := *f
			c.ViaEmbedPtr = false
			uc.required[name] = &c
		}
	}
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

// rankEnds checks that every declared form of every type has a finite
// value and records in e.ends each union form's end case, the case its
// depth-capped arbitrary draws first. A form ends in round n when every
// value it must hold (needsEnded) names a form that ended in an earlier
// round; a union's end case is its first case, in case order, that ends in
// the first round any does. Go refuses a struct that holds itself by value,
// so only a Required entry, a Count's least items or, in a request, a member
// promoted through an embedded pointer can close a cycle of such values.
func (e *astEngine) rankEnds() error {
	ranked := map[Type]bool{}
	for _, u := range e.unions {
		ranked[u.Type.named()] = true
	}
	model := e.allForms()
	ended := e.rankRounds(model, ranked)
	byEntry := map[string]form{}
	for _, m := range model {
		byEntry[m.entry] = m
	}
	var errs []error
	for _, m := range model {
		if !ended[m.entry] {
			errs = append(errs, unended(m, ranked[m.ti.Type], unendedPath(m, byEntry, ended, ranked)))
		}
	}
	return errors.Join(errs...)
}

// unendedPath names one chain of values from form m that never ends, each
// step the first field its form requires that no finite value fills, down
// its collections, until a form repeats: "Dir.subs[] holds Dir".
func unendedPath(m form, model map[string]form, ended map[string]bool, ranked map[Type]bool) string {
	var steps []string
	for seen := map[string]bool{}; !seen[m.entry]; {
		seen[m.entry] = true
		f := m.unendedField(ended, ranked[m.ti.Type])
		if f == nil {
			break
		}
		step := m.ti.Name + "." + f.WireName
		for f.Kind == kindSlice {
			step, f = step+"[]", f.Elem
		}
		next, ok := model[refName(f, m.in)]
		if f.Kind != kindStruct || !ok {
			steps = append(steps, step)
			break
		}
		steps = append(steps, step+" holds "+next.ti.Name)
		m = next
	}
	return strings.Join(steps, ", ")
}

// unendedField is the first field m requires that no finite value fills,
// in its first case for a ranked union, or nil.
func (m form) unendedField(ended map[string]bool, ranked bool) *fieldInfo {
	fields := make([]*fieldInfo, 0, len(m.ti.Fields))
	if u := m.ti.Union; ranked && len(u.cases) > 0 {
		fields = m.ti.caseFields(&u.cases[0], m.in != nil)
	} else {
		for i := range m.ti.Fields {
			fields = append(fields, &m.ti.Fields[i])
		}
	}
	for _, f := range fields {
		if !needsEnded(f, m.in, false, ended) {
			return f
		}
	}
	return nil
}

// rankRounds ranks model's forms round by round (rankEnds), recording each
// ranked union's end case in e.ends, and answers the entries that end.
func (e *astEngine) rankRounds(model []form, ranked map[Type]bool) map[string]bool {
	e.ends = map[string]int{}
	ended := map[string]bool{}
	for {
		next := map[string]bool{}
		for _, m := range model {
			if ended[m.entry] {
				continue
			}
			if end, ok := m.endsWith(ended, ranked[m.ti.Type]); ok {
				next[m.entry] = true
				if ranked[m.ti.Type] {
					e.ends[m.entry] = end
				}
			}
		}
		if len(next) == 0 {
			return ended
		}
		maps.Copy(ended, next)
	}
}

// unended is the refusal of form m, which has no finite value, naming
// path (unendedPath).
func unended(m form, ranked bool, path string) error {
	form := ""
	if m.in != nil {
		form = " in its request form"
	}
	if ranked {
		return fmt.Errorf("wiregen: union %s%s: every case requires a field no finite value fills (%s)", goName(m.ti.Type), form, path)
	}
	return fmt.Errorf("wiregen: %s%s: a field it requires holds no finite value (%s)", typeLabel(m.ti.Type), form, path)
}

// endsWith reports whether m's value can end given the forms in ended and,
// for a ranked union, its first case that can; a union the quoting check
// dropped is ranked as the struct it is.
func (m form) endsWith(ended map[string]bool, ranked bool) (end int, ok bool) {
	ti := m.ti
	if ti.Union == nil || !ranked {
		for i := range ti.Fields {
			if !needsEnded(&ti.Fields[i], m.in, false, ended) {
				return 0, false
			}
		}
		return 0, true
	}
	for i := range ti.Union.cases {
		if allEnded(ti.caseFields(&ti.Union.cases[i], m.in != nil), m.in, ended) {
			return i, true
		}
	}
	return 0, false
}

// allEnded reports whether every field of fields has ended (needsEnded).
func allEnded(fields []*fieldInfo, in *inputs, ended map[string]bool) bool {
	for _, f := range fields {
		if !needsEnded(f, in, false, ended) {
			return false
		}
	}
	return true
}

// needsEnded reports whether every value f must hold in the form in names,
// as a member or, with elem, a collection element, names a form in ended:
// none when the form may leave f out or null; a struct's own form; and for
// a collection whose Count needs items, what its items must hold. A map can
// be empty, so it needs nothing.
func needsEnded(f *fieldInfo, in *inputs, elem bool, ended map[string]bool) bool {
	if (!elem && f.mayOmit(in)) || f.mayBeNull(in, elem) {
		return true
	}
	switch f.Kind {
	case kindStruct:
		return ended[refName(f, in)]
	case kindSlice:
		return f.leastItems() == 0 || needsEnded(f.Elem, in, true, ended)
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

// planRequestPayloads gives each case with a typed payload its request
// form: the answer form's shape with the case struct's pointers and omit
// options, as httpwire's binder reads the member (checkCases held the type).
func (ui *unionInfo) planRequestPayloads(u *Union) {
	_, cases, _ := httpwire.UnionCases(u.Type.rt)
	for i := range ui.cases {
		uc := &ui.cases[i]
		if uc.payload == nil {
			continue
		}
		ct := cases[uc.value]
		m := jsonshape.Members(ct)[u.Payload]
		depth, _, _ := pointerDepth(memberType(ct, m))
		f := *uc.payload
		f.Ptrs, f.Omittable, f.ViaEmbedPtr, f.RawNull = depth, m.Omittable, m.ViaPointer, false
		uc.payloadIn = &f
	}
}

// planCaseRaws gives each case a request copy of every member the union
// holds as raw JSON and the case types otherwise, its Draw the case
// struct's member as the member planner reads it, so its draws are what
// httpwire's binder decodes. A member whose type reaches a struct or map
// the registry lacks, or that cannot cross, keeps raw JSON's draw.
func (e *astEngine) planCaseRaws(u *Union, ui *unionInfo, ti *typeInfo) {
	_, cases, _ := httpwire.UnionCases(u.Type.rt)
	for i := range ui.cases {
		uc := &ui.cases[i]
		pkg := e.pkgs[cases[uc.value].PkgPath()]
		if pkg == nil || cases[uc.value].Name() == "" {
			continue
		}
		obj := pkg.Types.Scope().Lookup(cases[uc.value].Name())
		if obj == nil {
			continue
		}
		st, _ := obj.Type().Underlying().(*types.Struct)
		members, _ := jsonshape.Select(e.typeKey(obj.Type()), e.jsonFields)
		for _, m := range members {
			f := ti.field(m.Name)
			if c := uc.required[m.Name]; c != nil {
				f = c
			}
			leaf := memberStructField(st, m.Path)
			if m.Name == u.Payload || f == nil || f.Kind != kindRaw || leaf == nil || e.reachesUnlisted(leaf.Type(), map[types.Type]bool{}) {
				continue
			}
			plan := e.resolveMember(st, m, pkg, e.pkgs)
			if plan.Kind == kindRaw || len(plan.Refusals) > 0 || len(plan.InRefusals) > 0 {
				continue
			}
			c := *f
			c.Draw = &plan
			if uc.rawIn == nil {
				uc.rawIn = map[string]*fieldInfo{}
			}
			uc.rawIn[m.Name] = &c
		}
	}
}

// memberStructField is the field at the end of index path p in struct st,
// through embedded structs and pointers to them, or nil.
func memberStructField(st *types.Struct, p []int) *types.Var {
	for i, n := range p {
		if st == nil || n >= st.NumFields() {
			return nil
		}
		f := st.Field(n)
		if i == len(p)-1 {
			return f
		}
		t := types.Unalias(f.Type())
		if ptr, ok := t.(*types.Pointer); ok {
			t = types.Unalias(ptr.Elem())
		}
		st, _ = t.Underlying().(*types.Struct)
	}
	return nil
}

// reachesUnlisted reports whether a value of t holds a struct or map that
// no registry type names and encoding/json writes by its kind, which
// planning t would register as a type of the generated files.
func (e *astEngine) reachesUnlisted(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.(type) {
	case *types.Pointer:
		return e.reachesUnlisted(u.Elem(), seen)
	case *types.Slice:
		return e.reachesUnlisted(u.Elem(), seen)
	case *types.Map:
		return e.reachesUnlisted(u.Key(), seen) || e.reachesUnlisted(u.Elem(), seen)
	case *types.Struct:
		return true
	case *types.Named:
		if _, _, _, registered := e.gen.namedRef(u); registered {
			return false
		}
		if structOrMap(u) && jsonCodecs(u).Write == jsonshape.CodecKind {
			return true
		}
		if args := u.TypeArgs(); args != nil {
			for a := range args.Types() {
				if e.reachesUnlisted(a, seen) {
					return true
				}
			}
		}
		return e.reachesUnlisted(u.Underlying(), seen)
	}
	return false
}

// typedPayload is raw as a field of registered type pt: the same wire name
// and omit options, with pt's shape, one more pointer level and RawNull.
func (e *astEngine) typedPayload(raw *fieldInfo, pt Type) *fieldInfo {
	f := *raw
	ref := pt.named()
	name := e.gen.names[ref]
	f.Kind, f.TSType, f.Ref, f.RefName = kindStruct, name, ref, name
	if ti := e.byType[ref]; ti != nil && ti.Map != nil {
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
	members := e.gen.enums[tag.Ref].values
	if !slices.Equal(slices.Sorted(slices.Values(members)), values) {
		return nil, fmt.Errorf("cases %v must be exactly the members of tag enum %s", values, tag.Ref.Name)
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
// types it in a request or an answer and a field uc requires as its copy.
func (ti *typeInfo) caseFields(uc *unionCase, request bool) []*fieldInfo {
	out := make([]*fieldInfo, 0, 1+len(uc.fields))
	out = append(out, ti.field(ti.Union.tag))
	for _, name := range uc.fields {
		switch {
		case name == ti.Union.payload && request:
			out = append(out, uc.payloadIn)
		case request && uc.rawIn[name] != nil:
			out = append(out, uc.rawIn[name])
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
// its own, then each case's typed payloads and case-typed raw members, whose
// types its raw fields hide.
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
			uc := &ti.Union.cases[i]
			if uc.payload != nil {
				out = append(out, uc.payload)
			}
			for _, name := range slices.Sorted(maps.Keys(uc.rawIn)) {
				out = append(out, uc.rawIn[name])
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
		fields := ti.caseFields(uc, in != nil)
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
		g.emitFieldDecodes(&body, outType, tsLiteralKey(ti.Union.tag)+": tag", ti.caseFields(uc, false)[1:], path, used)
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

// arbForUnion renders a union's arbitrary in the form in names: a draw from
// any case, the tag fixed to the case's value. A union that can reach itself
// is depth-capped like a recursive struct, its end case's leaf first, since
// fast-check's oneof draws only its first arbitrary at maxDepth
// (https://fast-check.dev/docs/core-blocks/arbitraries/combiners/any/#oneof).
func (g *generator) arbForUnion(ti *typeInfo, in *inputs, recursive func(*fieldInfo) bool, end int) string {
	render := func(indent string, rec func(*fieldInfo) bool) []string {
		out := make([]string, 0, len(ti.Union.cases))
		for i := range ti.Union.cases {
			uc := &ti.Union.cases[i]
			fixed := map[string]string{ti.Union.tag: "fc.constant(\"" + tsStringLiteral(uc.value) + "\" as const)"}
			out = append(out, g.arbRecord(ti.caseFields(uc, in != nil), in, indent, rec, fixed))
		}
		return out
	}
	if recursive == nil {
		return "fc.oneof(\n    " + strings.Join(render("    ", nil), ",\n    ") + ",\n  )"
	}
	leaves := render("    ", recursive)
	leaves = append(append([]string{leaves[end]}, leaves[:end]...), leaves[end+1:]...)
	full := render("    ", nil)
	return "fc.oneof(\n    " + arbRecursionCap + ",\n    " + strings.Join(append(leaves, full...), ",\n    ") + ",\n  )"
}

// checkCases holds u to its type's Cases() (tag string, cases
// map[string]reflect.Type), the one source httpwire's binder reads: the
// same tag, the same case values, each case's fields its struct's JSON
// members besides the payload, and each payload type the type of that
// struct's payload member.
func checkCases(u *Union) error {
	if u.Type.rt == nil {
		return errors.New("its Type names no Go type to call Cases on; name it with TypeRef or TypeOf")
	}
	tag, cases, ok := httpwire.UnionCases(u.Type.rt)
	if !ok {
		return errors.New("has no Cases() (tag string, cases map[string]reflect.Type) on the value receiver, which httpwire's binder reads")
	}
	if tag != u.Tag {
		return fmt.Errorf("its Tag is %q, but its Cases names another tag", u.Tag)
	}
	// The binder reads the tag member by its Go kind, whatever text it writes.
	if !stringMember(u.Type.rt, tag) {
		return fmt.Errorf("tag %q is no member of a Go string kind, which httpwire's binder reads a tag as", u.Tag)
	}
	want := slices.Sorted(maps.Keys(u.Cases))
	missing := slices.DeleteFunc(slices.Clone(want), func(v string) bool { _, ok := cases[v]; return ok })
	extra := len(cases) - len(want) + len(missing)
	switch {
	case len(missing) > 0 && extra > 0:
		return fmt.Errorf("its Union lists the cases %v, which its Cases method does not name, and its Cases method names %d case(s) its Union does not list", missing, extra)
	case len(missing) > 0:
		return fmt.Errorf("its Union lists the cases %v, which its Cases method does not name", missing)
	case extra > 0:
		return fmt.Errorf("its Cases method names %d case(s) its Union does not list", extra)
	}
	for _, v := range want {
		if err := checkCase(u, v, cases[v]); err != nil {
			return err
		}
	}
	return nil
}

// checkCase holds case v of u to ct, the struct its type's Cases names:
// the same member names besides the payload, each with the union type's
// member type, pointer depth and presence, or required where u.Required
// lists it for v, and the payload member typed as u.PayloadTypes gives it.
func checkCase(u *Union, v string, ct reflect.Type) error {
	if ct == nil || ct.Kind() != reflect.Struct {
		return fmt.Errorf("case %q is %v in its Cases method, which is no struct", v, ct)
	}
	members := jsonshape.Members(ct)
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
	case pt != (Type{}) && !samePayload(TypeOf(memberType(ct, payload)), u.PayloadTypes[v]):
		return fmt.Errorf("case %q has the payload type %s, but %v carries %q as %v", v, pt.Name, ct, u.Payload, memberType(ct, payload))
	}
	return nil
}

// checkPresence holds each of case v's members to the union type's member
// of that name, as httpwire reads both: the same type under its pointers,
// unless the union holds the member as raw JSON, and the same pointer depth
// and presence in a request and in an answer, except that a member
// u.Required lists for v is required in both, with or without the union
// member's pointer. Their quoting is held once the sides the union crosses
// are known (checkUnionQuoting).
func checkPresence(u *Union, v string, ct reflect.Type, members map[string]jsonshape.Member, payload jsonshape.Member, carries bool) error {
	own := jsonshape.Members(u.Type.rt)
	required := u.Required[v]
	if carries && slices.Contains(required, u.Payload) && !requiredMember(payload) {
		return fmt.Errorf("case %q requires %q, but %v leaves it optional", v, u.Payload, ct)
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		m := members[name]
		o, ok := own[name]
		if !ok {
			return fmt.Errorf("case %q member %q is no member of %v", v, name, u.Type.rt)
		}
		mt, ot := memberType(ct, m), memberType(u.Type.rt, o)
		md, mterm, mends := pointerDepth(mt)
		od, oterm, oends := pointerDepth(ot)
		switch {
		case !mends:
			return fmt.Errorf("case %q member %q in %v is %v, which enters a cycle through pointers alone", v, name, ct, mt)
		case !oends:
			return fmt.Errorf("case %q member %q in %v is %v, which enters a cycle through pointers alone", v, name, u.Type.rt, ot)
		case mterm != oterm && oterm != rawMessage:
			return fmt.Errorf("case %q member %q is %v in %v but %v in %v", v, name, ot, u.Type.rt, mt, ct)
		case slices.Contains(required, name):
			if !requiredMember(m) {
				return fmt.Errorf("case %q requires %q, but %v leaves it optional", v, name, ct)
			}
		case md != od:
			return fmt.Errorf("case %q member %q is %v in %v but %v in %v", v, name, ot, u.Type.rt, mt, ct)
		case presence(m) != presence(o):
			return fmt.Errorf("case %q member %q is %s in %v but %s in %v", v, name, presence(o), u.Type.rt, presence(m), ct)
		}
	}
	return nil
}

// requiredMember reports whether httpwire's binder refuses m absent from a
// request and encoding/json writes it in every answer.
func requiredMember(m jsonshape.Member) bool {
	return !httpwire.RequestMemberOptional(m) && !m.MayOmitOnWrite()
}

// presence names where m may be left out: in a request, in an answer.
func presence(m jsonshape.Member) string {
	switch request, answer := httpwire.RequestMemberOptional(m), m.MayOmitOnWrite(); {
	case request && answer:
		return "optional"
	case request:
		return "optional in a request only"
	case answer:
		return "optional in an answer only"
	default:
		return "required"
	}
}

// stringMember reports whether struct t has JSON member name of a Go
// string kind under its pointers.
func stringMember(t reflect.Type, name string) bool {
	m, ok := jsonshape.Members(t)[name]
	if !ok {
		return false
	}
	_, mt, ends := pointerDepth(memberType(t, m))
	return ends && mt.Kind() == reflect.String
}

// memberType is the type of struct t's field that member m names.
func memberType(t reflect.Type, m jsonshape.Member) reflect.Type {
	return t.FieldByIndex(m.Path).Type
}

func quoting(m jsonshape.Member) string {
	write, read := m.QuotedOn(jsonshape.SideWrite), m.QuotedOn(jsonshape.SideRead)
	switch {
	case write && read:
		return "quoted by ,string"
	case write:
		return "quoted by ,string when written"
	case read:
		return "quoted by ,string when read"
	default:
		return "unquoted"
	}
}

// pointerDepth is the number of pointers t is behind and the type under
// them, and false when they lead back to a type met on the way (type P *P),
// as httpwire's walk checks: a second walker at half speed meets the first
// inside a cycle.
func pointerDepth(t reflect.Type) (depth int, terminal reflect.Type, ends bool) {
	n, slow := 0, t
	for ; t.Kind() == reflect.Pointer; n++ {
		if t = t.Elem(); n%2 == 1 {
			slow = slow.Elem()
		}
		if t == slow {
			return n, nil, false
		}
	}
	return n, t, true
}

// rawMessage is the raw JSON a union may hold a member as, whose bytes
// carry any case's type.
var rawMessage = reflect.TypeFor[json.RawMessage]()

// checkUnionQuoting holds each case member of every installed union an
// answer reaches, in the directions used gives, to the union type's member
// of that name in its ,string quoting as encoding/json writes both, the
// form the document publishes, and drops a union that fails from e.unions,
// so rankEnds ranks it as the plain struct it is; its union plan stays for
// every other check. The read side is the binder's alone (httpwire's
// caseMemberProblem).
func (e *astEngine) checkUnionQuoting(used map[Type]map[direction]bool) error {
	var errs []error
	kept := e.unions[:0]
	for _, u := range e.unions {
		if used[u.Type.named()][dirResponse] {
			if err := unionQuoting(u); err != nil {
				errs = append(errs, fmt.Errorf("wiregen: union %s: %w", goName(u.Type), err))
				continue
			}
		}
		kept = append(kept, u)
	}
	e.unions = kept
	return errors.Join(errs...)
}

// unionQuoting holds u's case members to its own on the write side;
// checkCases has held u to its Cases.
func unionQuoting(u *Union) error {
	_, cases, _ := httpwire.UnionCases(u.Type.rt)
	own := jsonshape.Members(u.Type.rt)
	for _, v := range slices.Sorted(maps.Keys(u.Cases)) {
		ct := cases[v]
		members := jsonshape.Members(ct)
		for _, name := range slices.Sorted(maps.Keys(members)) {
			m, o := members[name], own[name]
			if _, ot, _ := pointerDepth(memberType(u.Type.rt, o)); name == u.Payload || ot == rawMessage {
				continue
			}
			if m.QuotedOn(jsonshape.SideWrite) != o.QuotedOn(jsonshape.SideWrite) {
				return fmt.Errorf("case %q member %q is %s in %v but %s in %v", v, name, quoting(o), u.Type.rt, quoting(m), ct)
			}
		}
	}
	return nil
}

// samePayload reports whether a case struct's payload member type got is
// want: by Go type when want carries one, else by the key Generate
// rewrote want to.
func samePayload(got, want Type) bool {
	if want.rt != nil {
		return got.rt == want.rt
	}
	sp, err := spellingOfType(got)
	return err == nil && sp.key() == want.named()
}
