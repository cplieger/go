package jsonx

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"math/big"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrWrongKind is a [DecodeFault]'s class for a value its destination's Go
// type refuses: a JSON kind the type does not take, such as a string for an
// int, or a value of the right kind it cannot hold, such as 1.5 for an int or
// a string a time.Time cannot parse.
var ErrWrongKind = errors.New("jsonx: value does not fit its Go type")

// DecodeFault is one decode failure rendered without document bytes: its
// class, where the decoder stopped, the field path through the destination
// type and, for ErrWrongKind, the JSON kinds. Build one with [Fault].
type DecodeFault struct { //nolint:errname // named for Fault, which builds it from the decoder's own error
	// Class is the jsonx sentinel the failure matches: ErrMalformed,
	// ErrInvalidUTF8, ErrDuplicateKey, ErrTrailingData, ErrUnknownField,
	// ErrLimit or ErrWrongKind.
	Class error
	// path holds map keys, which are document text, so it is boxed.
	path *box[[]segment]
	// Want and Got are, for ErrWrongKind, the JSON kind the Go type takes
	// and the kind the document sent, each "string", "number", "object",
	// "array", "boolean" or "null", and "" where it is not known: a type
	// decoding its own JSON takes no one kind. They are equal when the kind
	// fits and the value does not.
	Want, Got string
	// Offset is the byte offset the decoder reported: the byte after the
	// faulting value for encoding/json's errors, the byte it starts at for
	// jsontext's and encoding/json/v2's, and a jsonx error's own Offset. For
	// a type refusal Unmarshal placed, it is the byte after the refused
	// token in the whole document; for one Unmarshal's decode returned
	// unplaced, it is -1.
	Offset int64
}

var _ error = (*DecodeFault)(nil)

// box holds a value two pointers away from the error that holds it. Under a
// verb that does not fit a pointer, such as %s or %t, fmt prints any pointer
// it meets inside the error again with %v from depth 0, which expands a
// pointer to a struct, array, slice or map; the inner pointer then prints as
// an address.
type box[T any] struct{ v *T }

func boxOf[T any](v T) *box[T] { return &box[T]{v: &v} }

// get reads b's value, the zero value for no box.
func (b *box[T]) get() T {
	if b == nil {
		var zero T
		return zero
	}
	return *b.v
}

// segment is one step of a fault's path: a declared member, an array index,
// or a map element whose key is document text.
type segment struct {
	// name is a member's declared name or an element's key.
	name  string
	index int
	kind  segKind
}

type segKind uint8

const (
	segMember segKind = iota
	segIndex
	segKey
)

// Error renders "<class>[ at byte <offset>][ in <path>][: want <kind>, got
// <kind>]", the offset only when it is not -1, the path as Path(nil) writes
// it and the kinds only when both are known and differ.
func (f *DecodeFault) Error() string {
	var b strings.Builder
	if f.Class == nil {
		b.WriteString("jsonx: refused")
	} else {
		b.WriteString(f.Class.Error())
	}
	if f.Offset != -1 {
		b.WriteString(" at byte ")
		b.WriteString(strconv.FormatInt(f.Offset, 10))
	}
	if p := f.Path(nil); p != "" {
		b.WriteString(" in ")
		b.WriteString(p)
	}
	if f.Want != "" && f.Got != "" && f.Want != f.Got {
		b.WriteString(": want " + f.Want + ", got " + f.Got)
	}
	return b.String()
}

// Unwrap returns Class.
func (f *DecodeFault) Unwrap() error { return f.Class }

// Path renders the field path, such as "items[2].tags[*]": a member by its
// declared JSON name, dot-joined, an index as "[n]" and a map element as
// "[*]", since its key is document text. mapKey, when non-nil, is given each
// key in turn and answers the text to write between the brackets, or false
// to end the path before that element. An unknown member's path is the
// object holding it. The path is "" for the top-level value or a failure
// Fault could not place.
func (f *DecodeFault) Path(mapKey func(key string) (string, bool)) string {
	var b strings.Builder
	for _, s := range f.path.get() {
		switch s.kind {
		case segMember:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.name)
		case segIndex:
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(s.index))
			b.WriteByte(']')
		case segKey:
			name := "*"
			if mapKey != nil {
				var ok bool
				if name, ok = mapKey(s.name); !ok {
					return b.String()
				}
			}
			b.WriteString("[" + name + "]")
		}
	}
	return b.String()
}

// Fault renders err, a failure decoding into a value of type dst, with no
// document bytes: a map key renders as [*] unless Path's hook names it. It
// reads the errors of encoding/json, encoding/json/v2, jsontext and jsonx,
// and answers false for any other. A [*ValueError] has a
// path only where Unmarshal placed it for dst's type, pointers aside, a bare
// encoding/json Field only where dst holds no interface and no type that
// decodes itself outside a fixed standard-library set, and a path enters a
// struct only through plain json tags. docs/capped-decoding.md has the rules.
func Fault(err error, dst reflect.Type) (*DecodeFault, bool) {
	if ve, ok := errors.AsType[*ValueError](err); ok {
		return ve.fault(dst)
	}
	return fault(err, dst)
}

// fault renders err with its path through dst, a nil dst giving none.
func fault(err error, dst reflect.Type) (*DecodeFault, bool) {
	at := func(p jsontext.Pointer, syntax bool) *box[[]segment] {
		if dst == nil {
			return nil
		}
		return pointerPath(dst, p, syntax)
	}
	if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		if errors.Is(se, jsonv2.ErrUnknownName) {
			// The pointer ends at the unknown name, which a fold could
			// match to a declared member.
			return &DecodeFault{Class: ErrUnknownField, Offset: se.ByteOffset, path: at(se.JSONPointer.Parent(), false)}, true
		}
		return &DecodeFault{
			Class: ErrWrongKind, Offset: se.ByteOffset, path: at(se.JSONPointer, false),
			Want: wantKind(se.GoType), Got: kindWord(se.JSONKind),
		}, true
	}
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		f := &DecodeFault{Class: ErrMalformed, Offset: se.ByteOffset, path: at(se.JSONPointer, true)}
		if errors.Is(se, jsontext.ErrDuplicateName) {
			f.Class = ErrDuplicateKey
		}
		return f, true
	}
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		f := &DecodeFault{Class: ErrWrongKind, Offset: te.Offset, Want: wantKind(te.Type), Got: valueKind(te.Value)}
		// A method decoding through encoding/json or encoding/json/v2
		// returns an error relative to its own value, which encoding/json
		// labels with dst's name, so a Field is placed only for a dst
		// whose decode runs no such method.
		if dst != nil && te.Field != "" && te.Struct == structName(dst) && selfContained(dst) {
			f.path = fieldPath(dst, te.Field, te.Type)
		}
		return f, true
	}
	if se, ok := errors.AsType[*json.SyntaxError](err); ok {
		return &DecodeFault{Class: ErrMalformed, Offset: se.Offset}, true
	}
	if oe, ok := errors.AsType[*OffsetError](err); ok {
		return &DecodeFault{Class: oe.Err, Offset: int64(oe.Offset)}, true
	}
	if le, ok := errors.AsType[*LimitError](err); ok {
		return &DecodeFault{Class: ErrLimit, Offset: int64(le.Offset)}, true
	}
	return nil, false
}

// structName is the name UnmarshalTypeError.Struct gives a decode into t:
// the root type's own, "" for an unnamed one. A Struct naming another type
// means the Field is relative to a value that decoded itself.
func structName(t reflect.Type) string {
	if s, ok := through(t); ok {
		return s.Name()
	}
	return ""
}

// pointerPath walks p's tokens, each exact, through t. A syntax error's
// pointer follows the document alone, which can hold an object where t has a
// list or a list where t has a map, so its path keeps only members t
// declares under the very names the document sent, and none an index could
// be.
func pointerPath(t reflect.Type, p jsontext.Pointer, syntax bool) *box[[]segment] {
	var segs []segment
	for tok := range p.Tokens() {
		u, ok := through(t)
		if !ok {
			break
		}
		seg, next, ok := step(u, tok)
		if _, index := indexToken(tok); !ok || (syntax && (seg.kind != segMember || seg.name != tok || index)) {
			break
		}
		segs = append(segs, seg)
		t = next
	}
	return boxOf(segs)
}

// fieldUnescaper undoes the RFC 6901 escapes encoding/json writes in each
// name of a Field.
var fieldUnescaper = strings.NewReplacer("~1", "/", "~0", "~")

// fieldPath walks field, a dot-joined Field split at every dot, through t to
// a value of type at.
func fieldPath(t reflect.Type, field string, at reflect.Type) *box[[]segment] {
	tokens := strings.Split(field, ".")
	for i, tok := range tokens {
		tokens[i] = fieldUnescaper.Replace(tok)
	}
	w := pathWalk{tokens: tokens, at: at, root: t, states: map[walkStep]*walkState{}}
	var segs []segment
	for n := w.walk(t).path; n != nil; n = n.next {
		s := n.seg
		if s.kind == segKey {
			s.name = strings.Join(tokens[n.from:], ".")
		}
		segs = append(segs, s)
	}
	return boxOf(segs)
}

// pathWalk resolves a dot-joined Field's tokens against a destination type.
type pathWalk struct {
	// at is the Go type the error names; root is the type decoded into.
	at, root reflect.Type
	states   map[walkStep]*walkState
	tokens   []string
}

type walkStep struct {
	t reflect.Type
	i int
}

type walkState struct {
	steps  []walkEdge
	res    walked
	member bool
	done   bool
}

type walkEdge struct {
	to  *walkState
	seg segment
}

// walked is a walk's path, which stops at the first token it does not
// resolve, and how many ways, capped at two, the fault can lie along it. A
// way is sure when it reaches a value of type at by declared steps, and not
// when it ends at a value the walk cannot see into, such as an interface, a
// map whose key is not split, or a type that decodes itself.
type walked struct {
	path *pathNode
	ways int
	sure bool
}

// pathNode is one segment of a walked path, shared by every path through
// it. A map key's name is tokens[from:], joined once the path is chosen.
type pathNode struct {
	next *pathNode
	seg  segment
	from int
}

// walk finds every state the tokens reach from t, then resolves them from
// the last token back. Every step goes to a later token, so a state is
// resolved after each state it steps to, and the walk never recurses: a
// Field's tokens can far outnumber the document's depth.
func (w *pathWalk) walk(t reflect.Type) walked {
	start := walkStep{t, 0}
	w.states[start] = &walkState{}
	queue := []walkStep{start}
	byToken := make([][]*walkState, len(w.tokens)+1)
	for k := 0; k < len(queue); k++ {
		s := w.states[queue[k]]
		byToken[queue[k].i] = append(byToken[queue[k].i], s)
		queue = w.expand(queue[k], s, queue)
	}
	for i := len(w.tokens); i >= 0; i-- {
		for _, s := range byToken[i] {
			if !s.done {
				s.res = s.pick()
			}
		}
	}
	return w.states[start].res
}

func (w *pathWalk) expand(at walkStep, s *walkState, queue []walkStep) []walkStep {
	if at.i == len(w.tokens) {
		s.done = true
		switch {
		case sameType(at.t, w.at):
			s.res = walked{ways: 1, sure: true}
		case dynamic(at.t):
			s.res = walked{ways: 1}
		}
		return queue
	}
	u, ok := through(at.t)
	switch {
	case !ok || dynamic(u) || (u.Kind() == reflect.Struct && planFor(u).vague):
		s.res, s.done = walked{ways: 1}, true
		return queue
	case u.Kind() == reflect.Map:
		s.res, s.done = w.key(at.i, u), true
		return queue
	case u.Kind() == reflect.Struct:
		s.member = true
		last := min(len(w.tokens), at.i+1+planFor(u).dots)
		for j := at.i + 1; j <= last; j++ {
			if name, ft, found := declared(u, strings.Join(w.tokens[at.i:j], ".")); found {
				queue = w.link(s, segment{kind: segMember, name: name}, walkStep{ft, j}, queue)
			}
		}
		return queue
	}
	seg, next, ok := step(u, w.tokens[at.i])
	if !ok {
		s.done = true
		return queue
	}
	return w.link(s, seg, walkStep{next, at.i + 1}, queue)
}

func (w *pathWalk) link(s *walkState, seg segment, at walkStep, queue []walkStep) []walkStep {
	to, ok := w.states[at]
	if !ok {
		to = &walkState{}
		w.states[at] = to
		queue = append(queue, at)
	}
	s.steps = append(s.steps, walkEdge{to: to, seg: seg})
	return queue
}

// pick resolves s from the states it steps to. A struct's steps are the
// runs of tokens naming one of its members, which can hold dots a Field does
// not tell from a nesting. The path takes a run when the fault can lie along
// it alone and either surely does or no other run names a member, or when it
// is the one run naming a member and the fault can lie along none. Anything
// else ends the path before the member, sure when one of the runs is.
func (s *walkState) pick() walked {
	if !s.member {
		return s.steps[0].walked()
	}
	var reached walked
	reaching, sure := 0, false
	for _, e := range s.steps {
		if e.to.res.ways > 0 {
			reached = e.walked()
			reaching++
			sure = sure || reached.sure
		}
	}
	switch {
	case reaching == 1 && (reached.sure || len(s.steps) == 1):
		return reached
	case reaching > 0:
		return walked{ways: min(reaching, 2), sure: sure}
	case len(s.steps) == 1:
		return s.steps[0].walked()
	default:
		return walked{}
	}
}

func (e walkEdge) walked() walked {
	r := e.to.res
	return walked{path: &pathNode{seg: e.seg, next: r.path}, ways: r.ways, sure: r.sure}
}

// step is the segment one exact token takes under t and the type below it,
// false where t declares none.
func step(t reflect.Type, tok string) (segment, reflect.Type, bool) {
	switch t.Kind() {
	case reflect.Struct:
		name, ft, found := declared(t, tok)
		return segment{kind: segMember, name: name}, ft, found
	case reflect.Slice, reflect.Array:
		n, ok := indexToken(tok)
		if !ok || (t.Kind() == reflect.Array && n >= t.Len()) {
			return segment{}, nil, false
		}
		return segment{kind: segIndex, index: n}, t.Elem(), true
	case reflect.Map:
		return segment{kind: segKey, name: tok}, t.Elem(), true
	default:
		return segment{}, nil, false
	}
}

// indexToken is the index tok names, false unless tok is the canonical
// decimal of an index, as a pointer and a Field write one.
func indexToken(tok string) (int, bool) {
	n, err := strconv.Atoi(tok)
	return n, err == nil && n >= 0 && strconv.Itoa(n) == tok
}

// key resolves the element of map m that tokens[i:] start in. A Field does
// not say where a key holding a dot ends, so a key is never split or read as
// an index: under a leaf value of the type the error names, the key is the
// rest of the Field. A key the error can be refusing, or any other value,
// ends the path at the map.
func (w *pathWalk) key(i int, m reflect.Type) walked {
	switch {
	case !leaf(m.Elem()) || w.refusable(i, m.Key()):
		return walked{ways: 1}
	case sameType(m.Elem(), w.at):
		return walked{path: &pathNode{seg: segment{kind: segKey}, from: i}, ways: 1, sure: true}
	default:
		return walked{}
	}
}

// refusable reports whether the key tokens[i:] can be one key type k
// refuses with an error naming k. A string key never is. An integer key is
// not when it is one token k takes and the root is selfContained.
func (w *pathWalk) refusable(i int, k reflect.Type) bool {
	if !sameType(k, w.at) {
		return false
	}
	if decodesItself(k) {
		return true
	}
	switch k.Kind() {
	case reflect.String:
		return false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return i != len(w.tokens)-1 || !takesKey(k, w.tokens[i]) || !selfContained(w.root)
	default:
		return true
	}
}

// takesKey reports whether encoding/json decodes key into the integer type
// k: a base-10 number ParseInt or ParseUint takes at k's width, or null.
func takesKey(k reflect.Type, key string) bool {
	var err error
	switch k.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		_, err = strconv.ParseInt(key, 10, k.Bits())
	default:
		_, err = strconv.ParseUint(key, 10, k.Bits())
	}
	return err == nil || key == kindNull
}

var selfContainedTypes sync.Map

// fixedDecoders are the standard library's types that decode themselves
// without a nested JSON decode: none of their methods returns an error
// positioned in another document. json.RawMessage is jsontext.Value.
var fixedDecoders = map[reflect.Type]bool{
	reflect.TypeFor[time.Time]():      true,
	reflect.TypeFor[jsontext.Value](): true,
	reflect.TypeFor[json.Number]():    true,
	reflect.TypeFor[netip.Addr]():     true,
	reflect.TypeFor[netip.AddrPort](): true,
	reflect.TypeFor[netip.Prefix]():   true,
	reflect.TypeFor[big.Int]():        true,
	reflect.TypeFor[big.Float]():      true,
	reflect.TypeFor[big.Rat]():        true,
}

// selfContained reports a type holding no interface and no type that
// decodes itself other than the fixedDecoders, pointers to them included.
// Such a decode can return another root's error, which encoding/json reports
// under t's name.
func selfContained(t reflect.Type) bool {
	if v, ok := selfContainedTypes.Load(t); ok {
		contained, _ := v.(bool)
		return contained
	}
	contained := true
	seen := map[reflect.Type]bool{}
	for work := []reflect.Type{t}; len(work) > 0 && contained; {
		u := work[len(work)-1]
		work = work[:len(work)-1]
		if !seen[u] && !fixedDecoders[pointee(u)] {
			seen[u] = true
			contained = u.Kind() != reflect.Interface && !decodesItself(u)
			work = appendFilled(work, u)
		}
	}
	selfContainedTypes.Store(t, contained)
	return contained
}

// appendFilled appends to work the types a decode into t fills directly.
func appendFilled(work []reflect.Type, t reflect.Type) []reflect.Type {
	switch t.Kind() {
	case reflect.Struct:
		for sf := range t.Fields() {
			if readField(&sf) {
				work = append(work, sf.Type)
			}
		}
	case reflect.Map:
		work = append(work, t.Key(), t.Elem())
	case reflect.Pointer, reflect.Slice, reflect.Array:
		work = append(work, t.Elem())
	}
	return work
}

// leaf reports a value no fault can lie below: one of a kind with no members
// or elements, or one that decodes itself with no UnmarshalJSONFrom, the
// method that can hand a value back to the default decoder.
func leaf(t reflect.Type) bool {
	t = pointee(t)
	if t == nil {
		return false
	}
	switch t.Kind() {
	case reflect.Interface:
		return false
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
		return decodesItself(t) && !t.Implements(unmarshalerFromType) && !reflect.PointerTo(t).Implements(unmarshalerFromType)
	default:
		return true
	}
}

// dynamic reports an interface, pointers aside, whose value's type a path
// cannot know.
func dynamic(t reflect.Type) bool {
	t = pointee(t)
	return t != nil && t.Kind() == reflect.Interface
}

// through is t with its pointers followed, false where a path cannot go
// below it: nil, a pointer cycle, or a type decoding its own JSON.
func through(t reflect.Type) (reflect.Type, bool) {
	t = pointee(t)
	if t == nil || decodesItself(t) {
		return nil, false
	}
	return t, true
}

// pointee is t with its pointers followed, nil for a pointer cycle such as
// type P *P.
func pointee(t reflect.Type) reflect.Type {
	seen := map[reflect.Type]bool{}
	for t != nil && t.Kind() == reflect.Pointer {
		if seen[t] {
			return nil
		}
		seen[t] = true
		t = t.Elem()
	}
	return t
}

// sameType reports whether t is at, pointers aside on both. A pointer cycle
// is no type, so it matches nothing, itself included.
func sameType(t, at reflect.Type) bool {
	p := pointee(t)
	return p != nil && p == pointee(at)
}

// declared returns the declared name and type of struct t's field the member
// key fills, by the plan's exact-then-folded match, false where it fills none
// or the plan cannot say.
func declared(t reflect.Type, key string) (string, reflect.Type, bool) {
	p := planFor(t)
	if p.vague {
		return "", nil, false
	}
	if ft, ok := p.exact[key]; ok && !p.dropped[key] {
		return key, ft, ft != nil
	}
	seen := foldKey(key)
	ft := p.folded[seen]
	if ft == nil {
		return "", nil, false
	}
	for name, nt := range p.exact {
		if nt != nil && foldKey(name) == seen {
			return name, ft, true
		}
	}
	return "", nil, false
}

// The JSON kind words Want and Got hold.
const (
	kindString  = "string"
	kindNumber  = "number"
	kindObject  = "object"
	kindArray   = "array"
	kindBoolean = "boolean"
	kindNull    = "null"
)

// wantKind is the JSON kind a value of t decodes from, "" where t takes
// more than one or decodes its own JSON.
func wantKind(t reflect.Type) string {
	t = pointee(t)
	switch {
	case t == nil:
		return ""
	case t.Implements(textUnmarshalerType) || reflect.PointerTo(t).Implements(textUnmarshalerType):
		if decodesJSON(t) {
			return ""
		}
		return kindString
	case decodesItself(t):
		return ""
	}
	switch t.Kind() {
	case reflect.Bool:
		return kindBoolean
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return kindNumber
	case reflect.String:
		return kindString
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 && !decodesItself(t.Elem()) {
			return "" // encoding/json reads a []byte from base64 text or an array of numbers
		}
		return kindArray
	case reflect.Array:
		return kindArray
	case reflect.Map, reflect.Struct:
		return kindObject
	default:
		return ""
	}
}

// decodesJSON reports a type with its own JSON method, which encoding/json
// prefers to its text method.
func decodesJSON(t reflect.Type) bool {
	for _, i := range []reflect.Type{unmarshalerType, unmarshalerFromType} {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

// valueKind is the JSON kind UnmarshalTypeError.Value names. Value can go
// on to quote the number sent, so only its first word is read.
func valueKind(v string) string {
	word, _, _ := strings.Cut(v, " ")
	switch word {
	case kindString, kindNumber, kindObject, kindArray, kindNull:
		return word
	case "bool":
		return kindBoolean
	default:
		return ""
	}
}

// kindWord is the JSON kind k names, "" for none.
func kindWord(k jsontext.Kind) string {
	switch k {
	case '"':
		return kindString
	case '0':
		return kindNumber
	case '{':
		return kindObject
	case '[':
		return kindArray
	case 't', 'f':
		return kindBoolean
	case 'n':
		return kindNull
	default:
		return ""
	}
}
