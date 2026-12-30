package httpwire

import (
	"cmp"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// The bound methods wiregen reads from source, each on the value receiver
// and each stating both ends; the decode calls the same ones, so one method
// is both the schema keyword and the runtime check.
type (
	ranged    interface{ Range() (lo, hi int64) }
	byteBound interface{ Bytes() (lo, hi int) }
	counted   interface{ Count() (lo, hi int) }
	// refuser names the field code a refused value of the type answers, in
	// place of the field-code map's.
	refuser interface{ Refusal() string }
	// enumerated lists every value a string or TextUnmarshaler type takes, in
	// the order a document lists them.
	enumerated interface{ Values() []string }
	// opened marks a Values list that may grow: an answer may carry a value
	// the list lacks, while a request still may not.
	opened interface{ Open() bool }
	// unioned names a struct's tag member and, per tag value, the struct
	// whose JSON members that case takes besides the tag; a member the
	// union type holds as json.RawMessage, or a pointer to one, may take its
	// own type there, as caseMemberProblem allows.
	unioned interface {
		Cases() (tag string, cases map[string]reflect.Type)
	}
)

// The parameter places the binder decodes, and the Endpoint fields they fill.
const (
	inQuery     = "query"
	inHeader    = "header"
	partParams  = "Params"
	partQuery   = "Query"
	partHeaders = "Headers"
)

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
)

// methodOf answers t's methods of interface I, every one taking no
// argument, when the zero value of t answers them: never for a pointer t,
// nor for a method reached through an embedded pointer or interface, which
// the zero value holds nil.
func methodOf[I any](t reflect.Type) (I, bool) {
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
		if _, value := declarer(t, want.Name); !value {
			return zero, false
		}
	}
	return m, true
}

// EnumValues answers the values the binder reads from t's Values(), and
// false when it reads none: t is a pointer, has no Values on its value
// receiver, or reaches it through an embedded pointer or interface.
func EnumValues(t reflect.Type) ([]string, bool) {
	if t == nil {
		return nil, false
	}
	e, ok := methodOf[enumerated](t)
	if !ok {
		return nil, false
	}
	return slices.Clone(e.Values()), true
}

// EnumOpen reports whether an answer may carry a value t's Values lacks, as
// t's Open says, read by EnumValues' rule.
func EnumOpen(t reflect.Type) bool {
	if t == nil {
		return false
	}
	o, ok := methodOf[opened](t)
	return ok && o.Open()
}

// openProblem says why t's Open says nothing: answering false, on a type
// with no Values, or with no Bytes to bound a value the list lacks.
func openProblem(t reflect.Type) string {
	o, ok := methodOf[opened](t)
	switch {
	case !ok:
		return ""
	case !o.Open():
		return fmt.Sprintf("type %s has Open answering false; a closed list declares no Open", t)
	case !hasMethod[enumerated](t):
		return fmt.Sprintf("type %s has Open and no Values; Open says that a Values list may grow", t)
	case !hasMethod[byteBound](t):
		return fmt.Sprintf("type %s has Open and no Bytes, which bounds a value its Values lacks; declare Bytes", t)
	}
	return ""
}

// UnionCases answers the tag and cases the binder reads from t's Cases(),
// and ok false when it reads none, by EnumValues' rule.
func UnionCases(t reflect.Type) (tag string, cases map[string]reflect.Type, ok bool) {
	if t == nil {
		return "", nil, false
	}
	u, ok := methodOf[unioned](t)
	if !ok {
		return "", nil, false
	}
	tag, cases = u.Cases()
	return tag, maps.Clone(cases), true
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

// declarer is the type that declares t's exported method name, which t or
// a pointer to it has, and whether every embedding down to it is a value;
// reflect lists no unexported method of a concrete type.
// Under the Go spec's selector rule the shallowest depth declaring the
// method wins, and reflect leaves out a method two embeddings declare at
// that depth, so the first declaration found walking by depth is the one
// t calls.
func declarer(t reflect.Type, name string) (owner reflect.Type, value bool) {
	level := []embedding{{t, true}}
	seen := map[reflect.Type]bool{}
	for len(level) > 0 {
		var next []embedding
		for _, e := range level {
			if ownsMethod(e.t, name) {
				return e.t, e.value
			}
			if e.t.Kind() == reflect.Struct && !seen[e.t] {
				seen[e.t] = true
				next = append(next, e.embedded()...)
			}
		}
		level = next
	}
	return nil, false
}

type embedding struct {
	t     reflect.Type
	value bool // every embedding from the walked type down to t is a value
}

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

func isTextType(t reflect.Type) bool { return reflect.PointerTo(t).Implements(textUnmarshalerType) }

// inBinderSet reports whether a path or query value of type t parses from
// text: a TextUnmarshaler, a string type with Bytes, a signed integer type
// with Range or a bool.
func inBinderSet(t reflect.Type) bool {
	if isTextType(t) {
		return true
	}
	switch t.Kind() {
	case reflect.String:
		_, ok := methodOf[byteBound](t)
		return ok
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		_, ok := methodOf[ranged](t)
		return ok
	case reflect.Bool:
		return true
	default:
		return false
	}
}

// unsafeRangeProblem says why integer type t cannot be a URL or header
// value: its Range passes the ±(2^53 - 1) a JavaScript number holds exactly
// (ECMA-262 Number.MAX_SAFE_INTEGER), so a TS caller could not send every
// value the binder takes.
func unsafeRangeProblem(field string, t reflect.Type) string {
	r, ok := methodOf[ranged](t)
	if !ok {
		return ""
	}
	if lo, hi := r.Range(); lo < -jsonx.MaxSafeInteger || hi > jsonx.MaxSafeInteger {
		return fmt.Sprintf("%s is %s, whose Range %d to %d passes the ±(2^53 - 1) a JavaScript number holds exactly; declare a string type", field, t, lo, hi)
	}
	return ""
}

// textField is one path or query field; name is its JSON name, as wiregen
// writes the parameter.
type textField struct {
	typ      reflect.Type // the value type, under the one pointer a query field may have
	name     string
	index    []int
	pointer  bool
	optional bool // a pointer, omitempty or omitzero: a query may leave it out
	cursor   bool // a Page's Cursor
	list     bool // a query value repeated, one element per occurrence
}

// textFields lists struct t's fields by wire name, an embedded struct's
// fields as t's own, with every reason a field cannot be decoded.
func textFields(t reflect.Type) (fields []textField, problems []string) {
	if t.Kind() != reflect.Struct {
		return nil, []string{fmt.Sprintf("%s is not a struct", t)}
	}
	seen := map[string]bool{}
	var walk func(t reflect.Type, at []int, inPage bool)
	walk = func(t reflect.Type, at []int, inPage bool) {
		for f := range t.Fields() {
			index := append(append([]int(nil), at...), f.Index...)
			tf, embedded, problem := textFieldOf(&f, index)
			switch {
			case problem != "":
				problems = append(problems, problem)
			case embedded:
				walk(f.Type, index, f.Type == pageType)
			case tf == nil:
			case seen[tf.name]:
				problems = append(problems, fmt.Sprintf("field %q is declared twice", tf.name))
			default:
				tf.list = isList(tf.typ)
				if p := fieldTypeProblem(tf, f.Type); p != "" {
					problems = append(problems, p)
				}
				if tf.typ == cursorType && !inPage {
					problems = append(problems, fmt.Sprintf("field %q is an httpwire.Cursor, which only an embedded httpwire.Page carries", tf.name))
				}
				seen[tf.name] = true
				tf.cursor = tf.typ == cursorType
				fields = append(fields, *tf)
			}
		}
	}
	walk(t, nil, false)
	return fields, problems
}

// isList reports whether t is a slice type with Count, which a query sends
// as one occurrence per element.
func isList(t reflect.Type) bool {
	_, ok := methodOf[counted](t)
	return ok && t.Kind() == reflect.Slice && !isTextType(t)
}

// fieldTypeProblem says why tf, declared as t, cannot be parsed from text.
func fieldTypeProblem(tf *textField, t reflect.Type) string {
	if !tf.list {
		if inBinderSet(tf.typ) {
			return unsafeRangeProblem(fmt.Sprintf("field %q", tf.name), tf.typ)
		}
		return fmt.Sprintf("field %q is %s, outside the types a path or query value parses into: "+
			"a TextUnmarshaler, a string type with Bytes, an integer type with Range or a bool, "+
			"or in a query a slice of one of them with Count", tf.name, t)
	}
	switch elem := tf.typ.Elem(); {
	case tf.pointer:
		return fmt.Sprintf("field %q is a query list behind a pointer; omitempty makes it optional", tf.name)
	case !inBinderSet(elem) || elem == cursorType:
		return fmt.Sprintf("field %q is a list of %s, outside the types a query value parses into", tf.name, elem)
	}
	return unsafeRangeProblem(fmt.Sprintf("field %q", tf.name), tf.typ.Elem())
}

// textFieldOf reads one struct field as encoding/json names it: nil for a
// field it skips, embedded for an untagged struct whose fields are its own.
func textFieldOf(f *reflect.StructField, index []int) (tf *textField, embedded bool, problem string) {
	tag := f.Tag.Get("json")
	name, opts, _ := strings.Cut(tag, ",")
	switch {
	case tag == "-":
		return nil, false, ""
	case f.Anonymous && name == "" && f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct:
		return nil, false, fmt.Sprintf("embeds %s; embed the struct itself", f.Type)
	case textEmbeds(f):
		return nil, true, ""
	case !f.IsExported():
		return nil, false, ""
	}
	tf = &textField{name: cmp.Or(name, f.Name), index: index, typ: f.Type}
	if tf.typ.Kind() == reflect.Pointer {
		tf.typ, tf.pointer = tf.typ.Elem(), true
	}
	tf.optional = tf.pointer || hasOption(opts, "omitempty") || hasOption(opts, "omitzero")
	return tf, false, ""
}

// textEmbeds reports whether the text encoding reads f's members as its
// struct's own: f embeds a struct by value under no json name.
func textEmbeds(f *reflect.StructField) bool {
	tag := f.Tag.Get("json")
	name, _, _ := strings.Cut(tag, ",")
	return f.Anonymous && tag != "-" && name == "" && f.Type.Kind() == reflect.Struct
}

func hasOption(opts, want string) bool {
	for o := range strings.SplitSeq(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

// refusalProblem says why t's Refusal is not a field code the envelope can
// carry, or why the decode never finds it (unreadableProblem).
func refusalProblem(t reflect.Type) string {
	if r, ok := methodOf[refuser](t); ok {
		if code := r.Refusal(); !isCode(code) {
			return fmt.Sprintf("type %s answers Refusal %q, which is not in the code grammar", t, code)
		}
		return ""
	}
	return unreadableProblem[refuser](t, "Refusal")
}

// unreadableProblem refuses a method of interface I, named name, that t
// declares with I's exact signature where the binder never reads it: on
// the pointer receiver, or promoted through an embedded pointer or
// interface (methodOf). The binder reads a value's rules, which a zero
// value of t answers, so such a declaration checks nothing. A method with
// another signature is no rule.
func unreadableProblem[I any](t reflect.Type, name string) string {
	switch {
	case !unreadable[I](t):
		return ""
	case t.Implements(reflect.TypeFor[I]()):
		return fmt.Sprintf("type %s has %s through an embedded pointer or interface, which the binder never reads, since a zero %s holds it nil; declare %s on %s", t, name, t, name, t)
	}
	if owner, _ := declarer(t, name); owner != nil && owner != t {
		// A pointer method of a type t embeds by value, which t's value
		// does not have.
		return fmt.Sprintf("type %s has %s's %s on %s's pointer receiver, which the binder never reads; declare it on %s's value receiver, or on %s", t, owner, name, owner, owner, t)
	}
	return fmt.Sprintf("type %s has %s on its pointer receiver, which the binder never reads; declare it on the value receiver", t, name)
}

// unreadable reports whether t declares I's method, with I's exact
// signature, where the binder never reads it (unreadableProblem).
func unreadable[I any](t reflect.Type) bool {
	return !hasMethod[I](t) && reflect.PointerTo(t).Implements(reflect.TypeFor[I]())
}

// partRuleProblems refuses each rule declared on part, a row's Params,
// Query or Headers struct, or on a struct whose fields it embeds as its own:
// the binder reads these field by field, so a rule belongs on the field's
// type.
func partRuleProblems(part reflect.Type) []problem {
	var out []problem
	for _, s := range fieldwise(part) {
		for _, r := range []struct {
			name     string
			declared bool
		}{
			{ruleValues, partRule[enumerated](s, ruleValues)},
			{ruleCases, partRule[unioned](s, ruleCases)},
			{ruleRange, partRule[ranged](s, ruleRange)},
			{ruleBytes, partRule[byteBound](s, ruleBytes)},
			{ruleCount, partRule[counted](s, ruleCount)},
			{ruleSet, partRule[setMarked](s, ruleSet)},
			{ruleOpen, partRule[opened](s, ruleOpen)},
			{ruleRefusal, partRule[refuser](s, ruleRefusal)},
		} {
			if r.declared {
				out = append(out, problem{s, fmt.Sprintf("type %s has %s, which the binder never reads on a Params, Query or Headers struct; put the rule on the field's type, hold an embedded pointer or interface as a named field, or delete the rule", s, r.name)})
			}
		}
	}
	return out
}

// fieldwise is part and every struct it embeds as fields of its own. A
// Headers struct embeds none: a header tag makes the struct one value.
func fieldwise(part reflect.Type) []reflect.Type {
	out := []reflect.Type{part}
	if part.Kind() != reflect.Struct {
		return out
	}
	for f := range part.Fields() {
		if _, header := f.Tag.Lookup("header"); !header && textEmbeds(&f) {
			out = append(out, fieldwise(f.Type)...)
		}
	}
	return out
}

// partRule reports whether s declares rule name or reaches it through an
// embedded pointer or interface. One of a type s embeds by value is judged
// at that type.
func partRule[I any](s reflect.Type, name string) bool {
	if !reflect.PointerTo(s).Implements(reflect.TypeFor[I]()) {
		return false
	}
	owner, value := declarer(s, name)
	return owner == s || !value
}

// unreadableRuleProblems is unreadableProblem for each rule t may declare:
// the rules the binder reads on both sides, wherever t sits.
func unreadableRuleProblems(t reflect.Type) []string {
	out := []string{
		unreadableProblem[enumerated](t, ruleValues),
		unreadableProblem[unioned](t, ruleCases),
		unreadableProblem[ranged](t, ruleRange),
		unreadableProblem[byteBound](t, ruleBytes),
		unreadableProblem[counted](t, ruleCount),
		unreadableProblem[setMarked](t, ruleSet),
		unreadableProblem[opened](t, ruleOpen),
	}
	return slices.DeleteFunc(out, func(p string) bool { return p == "" })
}

// typeRangeProblem says why integer type t's Range cannot be what it holds:
// empty, or reaching past its kind, which would publish values the decode
// refuses.
func typeRangeProblem(t reflect.Type) string {
	r, ok := methodOf[ranged](t)
	if !ok {
		return ""
	}
	lo, hi := r.Range()
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
	default:
		return fmt.Sprintf("type %s has a Range, which only a signed integer type takes", t)
	}
	bits := t.Bits()
	lowest, highest := int64(math.MinInt64), int64(math.MaxInt64)
	if bits < 64 {
		lowest, highest = -(int64(1) << (bits - 1)), int64(1)<<(bits-1)-1
	}
	if lo > hi || lo < lowest || hi > highest {
		return fmt.Sprintf("type %s has Range %d to %d, outside the %d to %d it holds", t, lo, hi, lowest, highest)
	}
	return ""
}

// The rule methods' names, as Derive's refusals name them.
const (
	ruleValues = "Values"
	ruleCases  = "Cases"
	ruleRange  = "Range"
	ruleBytes  = "Bytes"
	ruleCount  = "Count"
	ruleSet    = "Set"
	ruleOpen   = "Open"

	ruleRefusal = "Refusal"
)

// crossing is the form a value crosses the wire in at one position, which
// decides the rules its type takes there: Bytes and Values a text, Count
// and Set a list, Range a number.
type crossing uint8

const (
	crossOther  crossing = iota // a bool, base64 bytes, an object, a map or an array
	crossText                   // a JSON string, or a path, query or header value read as text
	crossList                   // a JSON array of a slice, or a query value repeated
	crossNumber                 // a JSON number, or an integer path, query or header value
	crossOwn                    // the type's own JSON form, which ownJSONProblem holds
)

func (f crossing) String() string {
	switch f {
	case crossText:
		return "text"
	case crossList:
		return "a list"
	case crossNumber:
		return "a number"
	default:
		return "another form"
	}
}

// jsonCrossing is the form a JSON value of t crosses in on side: its own for
// a type with a JSON method there, text for a text method or a string
// kind, a number for json.Number and a number kind, a list for a slice
// but a byte slice on side (isBytes), which crosses there as base64 text.
func jsonCrossing(t reflect.Type, side jsonshape.Side) crossing {
	switch jsonshape.CodecsOf(t).On(side) {
	case jsonshape.CodecJSON:
		return crossOwn
	case jsonshape.CodecText:
		return crossText
	case jsonshape.CodecKind:
	}
	switch k := t.Kind(); {
	case t == jsonNumberType:
		return crossNumber
	case k == reflect.String:
		return crossText
	case k == reflect.Slice && !isBytes(t, side):
		return crossList
	case isNumberKind(k):
		return crossNumber
	}
	return crossOther
}

// isBytes reports whether t, which the caller found to have no codec of its
// own on side, crosses there as base64 text. encoding/json also reads base64
// into a slice whose element has a reader, skipping the reader, which the
// binder refuses.
func isBytes(t reflect.Type, side jsonshape.Side) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && jsonshape.CodecsOf(t.Elem()).On(side) == jsonshape.CodecKind
}

// textCrossing is the form a path, query or header value of t crosses in,
// whatever JSON method t has: a list for a query value repeated (isList),
// text for a string or a TextUnmarshaler, a number for a number kind.
func textCrossing(t reflect.Type) crossing {
	switch {
	case isList(t):
		return crossList
	case t.Kind() == reflect.String || isTextType(t):
		return crossText
	case isNumberKind(t.Kind()):
		return crossNumber
	}
	return crossOther
}

func isNumberKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// boundProblems says why a rule t declares cannot hold a value crossing in
// f, t's form at its position: a rule on another form than its own, ends a
// value can never meet, a Values list t refuses or a Set over members with
// no text of their own. A listed Values entry is held as the position holds
// its text, through m: parseText where m is UnmarshalText, the binder's
// reader of a text part and a JSON text value, else textProblem. A type
// with its own form is ownJSONProblem's.
func boundProblems(t reflect.Type, f crossing, m jsonshape.Method) []string {
	if f == crossOwn {
		return nil
	}
	var out []string
	for _, r := range []struct {
		name string
		has  bool
		want crossing
	}{
		{ruleBytes, hasMethod[byteBound](t), crossText},
		{ruleValues, hasMethod[enumerated](t), crossText},
		{ruleCount, hasMethod[counted](t), crossList},
		{ruleSet, hasMethod[setMarked](t), crossList},
		{ruleRange, hasMethod[ranged](t), crossNumber},
	} {
		if r.has && f != r.want {
			out = append(out, fmt.Sprintf("type %s has %s, which only a value crossing as %s takes; it crosses as %s here", t, r.name, r.want, f))
		}
	}
	if len(out) > 0 {
		return out
	}
	return declProblems(t, func(v string) bool {
		if m == jsonshape.MethodUnmarshalText {
			return parseText(reflect.New(t).Elem(), v) == nil
		}
		return textProblem(t, m, v) == nil
	})
}

// declProblems' takes, when not nil, says whether a value t's Values lists
// is valid where t crosses; nil skips that check.
func declProblems(t reflect.Type, takes func(v string) bool) []string {
	var out []string
	if b, ok := methodOf[byteBound](t); ok {
		lo, hi := b.Bytes()
		out = append(out, boundEndsProblem(t, ruleBytes, lo, hi))
	}
	if c, ok := methodOf[counted](t); ok {
		lo, hi := c.Count()
		out = append(out, boundEndsProblem(t, ruleCount, lo, hi))
	}
	out = append(out, typeRangeProblem(t), setProblem(t), openProblem(t), valuesListProblem(t, takes))
	return slices.DeleteFunc(out, func(p string) bool { return p == "" })
}

// byteElemProblems validates the declarations of t's element, its Refusal
// on a request included, when t crosses side as base64 text, which carries
// no element by itself, so no crossing check applies.
func byteElemProblems(t reflect.Type, side jsonshape.Side) []string {
	if jsonshape.CodecsOf(t).On(side) != jsonshape.CodecKind || !isBytes(t, side) {
		return nil
	}
	e := t.Elem()
	out := append(unreadableRuleProblems(e), declProblems(e, nil)...)
	if side == jsonshape.SideRead {
		out = append(out, refusalProblem(e))
	}
	return slices.DeleteFunc(out, func(p string) bool { return p == "" })
}

// boundEndsProblem says why t's method, a Bytes or Count bound of lo to
// hi, has ends a value can never meet.
func boundEndsProblem(t reflect.Type, method string, lo, hi int) string {
	if lo < 0 || lo > hi || hi < 1 {
		return fmt.Sprintf("type %s has %s %d to %d; a bound takes 0 <= lo <= hi and hi >= 1", t, method, lo, hi)
	}
	return ""
}

// valuesListProblem says why t's Values cannot be the values it takes:
// none, one twice, or one takes refuses (takes nil refuses none).
func valuesListProblem(t reflect.Type, takes func(v string) bool) string {
	e, ok := methodOf[enumerated](t)
	if !ok {
		return ""
	}
	vals := e.Values()
	if len(vals) == 0 {
		return fmt.Sprintf("type %s has Values listing no value", t)
	}
	seen := map[string]bool{}
	for _, v := range vals {
		if seen[v] {
			return fmt.Sprintf("type %s has Values listing %q twice", t, v)
		}
		seen[v] = true
		if takes != nil && !takes(v) {
			return fmt.Sprintf("type %s has Values listing %q, which its type refuses", t, v)
		}
	}
	return ""
}

// keyProblem says why map t's key cannot cross side, or declares a rule
// its form does not take, for a map with no form of its own on side, which
// keyProblems checks first and which adds the rules the binder never reads.
// A key is a terminal position: its plan (jsonshape.PlanKeyOf) decides its
// form, and its own rules hold the name it crosses as: a Range a decimal,
// Bytes and Values a string's or text name, read through the type's reader
// where the plan reads; no key takes Count, Set or Cases.
func keyProblem(t reflect.Type, side jsonshape.Side) string {
	k := t.Key()
	plan, why := jsonshape.PlanKeyOf(k, side)
	if why != "" {
		return fmt.Sprintf("type %s has map key %s, which %s", t, k, why)
	}
	decimal := plan.Form == jsonshape.KeyDecimal
	for _, r := range []struct {
		name       string
		has, takes bool
	}{
		{ruleRange, hasMethod[ranged](k), decimal},
		{ruleBytes, hasMethod[byteBound](k), !decimal},
		{ruleValues, hasMethod[enumerated](k), !decimal},
		{ruleCount, hasMethod[counted](k), false},
		{ruleSet, hasMethod[setMarked](k), false},
		{ruleCases, hasMethod[unioned](k), false},
	} {
		if r.has && !r.takes {
			return fmt.Sprintf("type %s has map key %s, with %s, which a key named by its %s does not take; drop %s", t, k, r.name, keyFormName(plan.Form), r.name)
		}
	}
	if decimal {
		return typeRangeProblem(k)
	}
	if b, ok := methodOf[byteBound](k); ok {
		lo, hi := b.Bytes()
		if p := boundEndsProblem(k, ruleBytes, lo, hi); p != "" {
			return p
		}
	}
	if p := embeddedMethodProblem(k, plan.Method); p != "" {
		return p
	}
	if p := openProblem(k); p != "" {
		return p
	}
	return valuesListProblem(k, func(v string) bool {
		if plan.Method == jsonshape.MethodUnmarshalText {
			return parseText(reflect.New(k).Elem(), v) == nil
		}
		return textProblem(k, plan.Method, v) == nil
	})
}

// keyProblems is keyProblem's reason with each rule map t's key declares
// where the binder never reads it, which no key plan hides.
func keyProblems(t reflect.Type, side jsonshape.Side) []string {
	if t.Kind() != reflect.Map || jsonshape.CodecsOf(t).On(side) != jsonshape.CodecKind {
		return nil
	}
	out := unreadableRuleProblems(t.Key())
	if p := keyProblem(t, side); p != "" {
		out = append(out, p)
	}
	return out
}

func keyFormName(f jsonshape.KeyForm) string {
	switch f {
	case jsonshape.KeyLiteral:
		return "string"
	case jsonshape.KeyDecimal:
		return "decimal"
	default:
		return "text"
	}
}

// ownJSONProblem refuses a type with its own JSON form on side that also
// declares a rule the binder's walk would check: the walk hands such a
// type to its method and checks nothing more.
func ownJSONProblem(t reflect.Type, side jsonshape.Side) string {
	if jsonshape.CodecsOf(t).On(side) != jsonshape.CodecJSON {
		return ""
	}
	verb := "decodes"
	if side == jsonshape.SideWrite {
		verb = "encodes"
	}
	for _, m := range []struct {
		name string
		has  bool
	}{
		{ruleValues, hasMethod[enumerated](t)},
		{ruleCases, hasMethod[unioned](t)},
		{ruleRange, hasMethod[ranged](t)},
		{ruleBytes, hasMethod[byteBound](t)},
		{ruleCount, hasMethod[counted](t)},
		{ruleSet, hasMethod[setMarked](t)},
		{ruleOpen, hasMethod[opened](t)},
	} {
		if m.has {
			return fmt.Sprintf("type %s %s its own JSON, so its %s is never checked; check it in that method and drop %s", t, verb, m.name, m.name)
		}
	}
	return ""
}

// addressProblem refuses a value t stores by value where encoding/json may
// not address it (a struct member, an array item, a map value or a Null's
// V) when its preferred writer needs an address (WriteNeedsAddress). A
// slice's items are addressed.
func addressProblem(t reflect.Type) string {
	if t.Kind() == reflect.Slice {
		return ""
	}
	for _, h := range stored(t, jsonshape.SideWrite) {
		if h.Kind() != reflect.Pointer && jsonshape.CodecsOf(h).WriteNeedsAddress {
			m := jsonshape.PreferredMethod(h, jsonshape.SideWrite)
			return fmt.Sprintf("type %s holds %s by value, where encoding/json may not address it, and that type's preferred writer %s needs an address; hold a pointer, or move the method to a value receiver", t, h, m)
		}
	}
	return ""
}

func hasMethod[I any](t reflect.Type) bool {
	_, ok := methodOf[I](t)
	return ok
}

// caseMemberProblem says why union t's case v cannot take its member name,
// m, as t's own members carry it on side, or "". A member t holds as raw
// JSON keeps no set the binder sorts: its value is the bytes as sent or
// written.
func caseMemberProblem(t reflect.Type, side jsonshape.Side, v, tag, name string, members map[string]jsonMember, m jsonMember) string {
	own, ok := members[name]
	switch {
	case name == tag:
		return fmt.Sprintf("type %s has case %q with member %q, its tag", t, v, name)
	case !ok:
		return fmt.Sprintf("type %s has case %q with member %q, which it does not carry", t, v, name)
	case deref(own.t) == rawMessageType && holdsSet(m.t, side):
		return fmt.Sprintf("type %s has case %q with member %q of type %s, which holds a set, but it holds the member as raw JSON, whose bytes the binder neither sorts nor rids of repeats; hold the member as its type", t, v, name, m.t)
	case deref(own.t) == rawMessageType && holdsSecret(m.t):
		return fmt.Sprintf("type %s has case %q with member %q of type %s, which holds a Secret, but it holds the member as raw JSON, which any log shows; hold the member as its type", t, v, name, m.t)
	case deref(own.t) == rawMessageType:
		return ""
	case deref(own.t) != deref(m.t):
		member, carried := typeNames(m.t, own.t)
		return fmt.Sprintf("type %s has case %q with member %q of type %s, but it carries %s", t, v, name, member, carried)
	case own.QuotedOn(side) != m.QuotedOn(side):
		return fmt.Sprintf("type %s has case %q with member %q, whose ,string option differs from its own, so the case carries it in another form; give both the same option", t, v, name)
	}
	return ""
}

// unionProblem says why t's Cases cannot be checked on side, where its
// members carry it: a tag that is no string member of t, no case, or a
// case member t does not carry as that type.
func unionProblem(t reflect.Type, side jsonshape.Side) string {
	u, ok := methodOf[unioned](t)
	switch codec := jsonshape.CodecsOf(t).On(side); {
	case codec == jsonshape.CodecJSON:
		// ownJSONProblem refuses Cases beside a JSON method of the type's own.
		return ""
	case !ok && codec == jsonshape.CodecKind && t.Kind() == reflect.Struct:
		return flattenedCases(t)
	case !ok:
		return ""
	case codec != jsonshape.CodecKind || t.Kind() != reflect.Struct:
		return strayCases(t, u)
	}
	tag, cases := u.Cases()
	members := jsonMembers(t)
	m, tagged := members[tag]
	if !tagged {
		return noStringTag(t, tag)
	}
	if p := unionTagProblem(t, side, tag, m); p != "" {
		return p
	}
	if len(cases) == 0 {
		return fmt.Sprintf("type %s has Cases listing no case", t)
	}
	for _, v := range slices.Sorted(maps.Keys(cases)) {
		if p := cmp.Or(caseTagProblem(t, side, tag, v, deref(m.t)), caseProblem(t, side, v, tag, cases[v], members)); p != "" {
			return p
		}
	}
	return ""
}

func noStringTag(t reflect.Type, tag string) string {
	return fmt.Sprintf("type %s has Cases tagged %q, which is no string member of it", t, tag)
}

// unionTagProblem says why m, member tag of union t, tells no cases apart on side.
func unionTagProblem(t reflect.Type, side jsonshape.Side, tag string, m jsonMember) string {
	switch tt := deref(m.t); {
	case tt.Kind() != reflect.String || tt == jsonNumberType:
		return noStringTag(t, tag)
	case m.QuotedOn(side):
		return fmt.Sprintf("type %s has Cases tagged %q under a ,string option, which writes the tag inside another string; drop the option", t, tag)
	case EnumOpen(tt):
		return fmt.Sprintf("type %s has Cases tagged %q of type %s, whose Open lets a value name no case; give the tag a type with no Open", t, tag, tt)
	}
	return ""
}

// strayCases refuses the Cases u of t, a value that crosses here as no struct
// with members, unless one side of a JSON body carries its members and so
// reads them.
func strayCases(t reflect.Type, u unioned) string {
	if t.Kind() == reflect.Struct {
		codecs := jsonshape.CodecsOf(t)
		tag, _ := u.Cases()
		if _, tagged := jsonMembers(t)[tag]; tagged && (codecs.Read == jsonshape.CodecKind || codecs.Write == jsonshape.CodecKind) {
			return ""
		}
	}
	return fmt.Sprintf("type %s has Cases where no struct's members are read, so nothing reads them; declare them on the struct whose tag they name, and hold that struct in a named field", t)
}

// flattenedCases refuses a union whose members t, a struct with no Cases,
// takes for its own, since a value of t is then held to no case.
func flattenedCases(t reflect.Type) string {
	members := jsonMembers(t)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		path := members[name].Path
		for depth := 1; depth < len(path); depth++ {
			if from := deref(t.FieldByIndex(path[:depth]).Type); hasMethod[unioned](from) {
				return fmt.Sprintf("type %s takes the members of %s for its own and has no Cases, so nothing reads those of %s; hold it in a named field", t, from, from)
			}
		}
	}
	return ""
}

// caseTagProblem says why no value of tagType, the type of union t's tag, names
// case v on side: v is empty, which a tag of null would read as, or the
// type's Values lack it, its Bytes do not take it or its text reader refuses
// it. A type with a JSON method of its own holds its rules itself.
func caseTagProblem(t reflect.Type, side jsonshape.Side, tag, v string, tagType reflect.Type) string {
	codec := jsonshape.CodecsOf(tagType).On(side)
	switch {
	case v == "":
		return fmt.Sprintf("type %s has a case with no name for its tag %q; name it", t, tag)
	case codec == jsonshape.CodecJSON:
		return ""
	}
	if values, ok := EnumValues(tagType); ok && !slices.Contains(values, v) {
		return fmt.Sprintf("type %s has case %q, which the Values of its tag %q, of type %s, lack", t, v, tag, tagType)
	}
	if b, ok := methodOf[byteBound](tagType); ok {
		if lo, hi := b.Bytes(); len(v) < lo || len(v) > hi {
			return fmt.Sprintf("type %s has case %q, whose %d bytes are outside the %d to %d of its tag %q, of type %s", t, v, len(v), lo, hi, tag, tagType)
		}
	}
	if codec == jsonshape.CodecText && side == jsonshape.SideRead && parseText(reflect.New(tagType).Elem(), v) != nil {
		return fmt.Sprintf("type %s has case %q, which the text reader of its tag %q, of type %s, refuses", t, v, tag, tagType)
	}
	return ""
}

// caseProblem says why union t's case v cannot be ct: no struct, or one
// with a member t does not carry so.
func caseProblem(t reflect.Type, side jsonshape.Side, v, tag string, ct reflect.Type, members map[string]jsonMember) string {
	if ct == nil || ct.Kind() != reflect.Struct {
		return fmt.Sprintf("type %s has case %q of type %v, which is no struct", t, v, ct)
	}
	if p := badName(ct); p != "" {
		return p
	}
	cm := jsonMembers(ct)
	for _, name := range slices.Sorted(maps.Keys(cm)) {
		if p := caseMemberProblem(t, side, v, tag, name, members, cm[name]); p != "" {
			return p
		}
	}
	return ""
}

// deref is t with its pointers removed; on a pointer cycle (type P *P) it
// answers a pointer type of the cycle.
func deref(t reflect.Type) reflect.Type {
	t, _ = endOf(t, func(t reflect.Type) (reflect.Type, bool) {
		if t.Kind() != reflect.Pointer {
			return nil, false
		}
		return t.Elem(), true
	})
	return t
}

// through is the type encoding/json carries a t as on side once its
// pointers and its Nulls on side are opened, and false when they lead back
// to a type met on the way: type P *P, or a Null of a pointer to itself.
func through(t reflect.Type, side jsonshape.Side) (reflect.Type, bool) {
	return endOf(t, func(t reflect.Type) (reflect.Type, bool) {
		if t.Kind() == reflect.Pointer {
			return t.Elem(), true
		}
		return nullElem(t, side)
	})
}

// endOf follows hop from t to the first type hop takes no step from, and
// answers false, with a type of the cycle, when hop leads back to a type
// met on the way. It keeps no list: a second walker at half speed meets
// the first inside any cycle (Floyd's check).
func endOf(t reflect.Type, hop func(reflect.Type) (reflect.Type, bool)) (reflect.Type, bool) {
	slow := t
	for i := 0; ; i++ {
		next, ok := hop(t)
		if !ok {
			return t, true
		}
		if t = next; i%2 == 1 {
			slow, _ = hop(slow)
		}
		if t == slow {
			return t, false
		}
	}
}

// cycleProblem refuses a type whose pointers and Nulls on side lead back
// to a type met on the way, with no JSON object or array between, which
// the binder's walks of that side would follow without end.
func cycleProblem(t reflect.Type, side jsonshape.Side) string {
	if _, ends := through(t, side); ends {
		return ""
	}
	return fmt.Sprintf("type %s enters a cycle through pointers and httpwire.Null alone on the %s side, with no JSON object or array between; hold the inner value in a struct member or a list", t, map[jsonshape.Side]string{jsonshape.SideRead: "read", jsonshape.SideWrite: "write"}[side])
}

// embeddedMethodProblem refuses t when m, a method encoding/json or the
// binder calls on a value of t, is promoted through an embedded pointer or
// interface at any depth: the call reaches its receiver through that
// embedding, which may be nil, as a new t, which a request decodes into,
// holds every one. The declaration is refused whether or not the method
// guards a nil receiver itself.
func embeddedMethodProblem(t reflect.Type, m jsonshape.Method) string {
	if m == "" {
		return ""
	}
	owner, value := declarer(t, string(m))
	if owner == nil || value {
		return ""
	}
	return fmt.Sprintf("type %s has %s's %s through an embedded pointer or interface, which may be nil when encoding/json calls it; hold %s as a named member, embed a concrete type by value, or declare %s on %s", t, owner, m, owner, m, t)
}

// textPartProblems' parts and seen are separate visited sets, since a type
// that is both a part and a field's type takes both checks.
func textPartProblems(part reflect.Type, fields []textField, parts, seen map[reflect.Type]bool) []problem {
	var out []problem
	if !parts[part] {
		parts[part] = true
		out = partRuleProblems(part)
	}
	for _, t := range textFieldTypes(fields) {
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, problemsOf(t, textTypeProblems(t))...)
	}
	return out
}

func textTypeProblems(t reflect.Type) []string {
	out := unreadableRuleProblems(t)
	if isTextType(t) {
		if p := embeddedMethodProblem(t, jsonshape.MethodUnmarshalText); p != "" {
			// The Values check below reads a text through this method.
			return append(out, p)
		}
	}
	if p := refusalProblem(t); p != "" {
		out = append(out, p)
	}
	return append(append(out, casesOnText(t)...), boundProblems(t, textCrossing(t), jsonshape.MethodUnmarshalText)...)
}

func casesOnText(t reflect.Type) []string {
	if u, ok := methodOf[unioned](t); ok {
		if p := strayCases(t, u); p != "" {
			return []string{p}
		}
	}
	return nil
}

func textFieldTypes(fields []textField) []reflect.Type {
	var out []reflect.Type
	for _, f := range fields {
		out = append(out, f.typ)
		if f.list {
			out = append(out, deref(f.typ.Elem()))
		}
	}
	return out
}

// refusalProblems is every rule a request body's type t reaches declares
// that its JSON form cannot hold, the decode does not check one way, or the
// binder never reads.
func refusalProblems(t reflect.Type, v visits) []problem {
	return typeProblems(t, jsonshape.SideRead, v, func(t reflect.Type) []string {
		out := unreadableRuleProblems(t)
		if p := embeddedMethodProblem(t, jsonshape.PreferredMethod(t, jsonshape.SideRead)); p != "" {
			// The Values check below reads a text through this method.
			return append(out, p)
		}
		for _, p := range []string{
			cycleProblem(t, jsonshape.SideRead), refusalProblem(t), badNameProblem(t, jsonshape.SideRead), ambiguousProblem(t), decodeProblem(t, jsonshape.SideRead), unionProblem(t, jsonshape.SideRead), ownJSONProblem(t, jsonshape.SideRead), offerProblem(t),
		} {
			if p != "" {
				out = append(out, p)
			}
		}
		out = append(out, keyProblems(t, jsonshape.SideRead)...)
		out = append(out, byteElemProblems(t, jsonshape.SideRead)...)
		return append(out, boundProblems(t, jsonCrossing(t, jsonshape.SideRead), jsonshape.PreferredMethod(t, jsonshape.SideRead))...)
	})
}

// answerProblems is every rule an answer type t reaches that its type
// cannot hold, encoding/json does not write one way, or the binder never
// reads, which a generator would publish.
func answerProblems(t reflect.Type, v visits) []problem {
	out := typeProblems(t, jsonshape.SideWrite, v, func(t reflect.Type) []string {
		var out []string
		// The root check after the walk and addressProblem refuse a writer
		// that needs an address at the root and in the stored slots
		// addressProblem covers, so the embedding check judges the selected
		// writer alone.
		for _, p := range []string{
			cycleProblem(t, jsonshape.SideWrite), embeddedMethodProblem(t, jsonshape.PreferredMethod(t, jsonshape.SideWrite)), badNameProblem(t, jsonshape.SideWrite), secretProblem(t), decodeProblem(t, jsonshape.SideWrite), unionProblem(t, jsonshape.SideWrite), ownJSONProblem(t, jsonshape.SideWrite), offerProblem(t), addressProblem(t),
		} {
			if p != "" {
				out = append(out, p)
			}
		}
		out = append(out, keyProblems(t, jsonshape.SideWrite)...)
		out = append(out, unreadableRuleProblems(t)...)
		out = append(out, byteElemProblems(t, jsonshape.SideWrite)...)
		return append(out, boundProblems(t, jsonCrossing(t, jsonshape.SideWrite), jsonshape.PreferredMethod(t, jsonshape.SideWrite))...)
	})
	if t.Kind() != reflect.Pointer && jsonshape.CodecsOf(t).WriteNeedsAddress {
		m := jsonshape.PreferredMethod(t, jsonshape.SideWrite)
		out = slices.Insert(out, 0, problem{t, fmt.Sprintf("type %s is written by value, which encoding/json does not address, and its preferred writer %s needs an address; move the method to a value receiver", t, m)})
	}
	return out
}

type visits map[reflect.Type]bool

func newVisits() visits { return visits{} }

// typeProblems is check's problems of every type t reaches on side, each
// type checked once.
func typeProblems(t reflect.Type, side jsonshape.Side, v visits, check func(reflect.Type) []string) []problem {
	if t == nil {
		return nil
	}
	if t = deref(t); v[t] {
		return nil
	}
	v[t] = true
	out := problemsOf(t, check(t))
	for _, next := range reached(t, side) {
		out = append(out, typeProblems(next, side, v, check)...)
	}
	return out
}

// reached is the types the binder's walks read t's values through on
// side: the stored ones, and a union's case members' types, which its
// walk reads whatever its members hold them as; a case's own struct is a
// description of its members, never a value.
func reached(t reflect.Type, side jsonshape.Side) []reflect.Type {
	out := stored(t, side)
	if u, ok := methodOf[unioned](t); ok && jsonshape.CodecsOf(t).On(side) == jsonshape.CodecKind {
		_, cases := u.Cases()
		for _, v := range slices.Sorted(maps.Keys(cases)) {
			ct := cases[v]
			if ct == nil || ct.Kind() != reflect.Struct {
				continue
			}
			members := jsonMembers(ct)
			for _, name := range slices.Sorted(maps.Keys(members)) {
				out = append(out, members[name].t)
			}
		}
	}
	return out
}

// stored is the types encoding/json carries t's values through on side:
// its JSON members' types (jsonshape.Select), its element type, a Null's T
// and what each of an Offers' offers holds; none for another type with its own form on side, or for a byte slice
// crossing as base64 (isBytes), whose element never crosses by itself
// (byteElemProblems). A map's key crosses as a name (keyProblems).
func stored(t reflect.Type, side jsonshape.Side) []reflect.Type {
	if rows, _ := offerRowsOf(t); rows != nil {
		// Offers' methods carry what each offer holds as encoding/json does.
		out := make([]reflect.Type, len(rows))
		for i := range rows {
			out[i] = rows[i].Holds
		}
		return out
	}
	if elem, ok := nullElem(t, side); ok {
		// Null[T]'s methods carry T as encoding/json carries it.
		return []reflect.Type{elem}
	}
	if jsonshape.CodecsOf(t).On(side) != jsonshape.CodecKind {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		members, _ := jsonshape.Select(t, jsonshape.Fields)
		out := make([]reflect.Type, 0, len(members))
		for _, m := range members {
			out = append(out, t.FieldByIndex(m.Path).Type)
		}
		return out
	case reflect.Map, reflect.Slice, reflect.Array:
		if isBytes(t, side) {
			return nil
		}
		return []reflect.Type{t.Elem()}
	default:
		// A scalar has no member types.
		return nil
	}
}
