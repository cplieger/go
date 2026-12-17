package jsonx

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
	// path is behind a pointer so fmt's %#v prints an address, never a
	// map key.
	path *faultPath
	// Want and Got are, for ErrWrongKind, the JSON kind the Go type takes
	// and the kind the document sent, each "string", "number", "object",
	// "array", "boolean" or "null", and "" where it is not known: a type
	// decoding its own JSON takes no one kind. They are equal when the kind
	// fits and the value does not.
	Want, Got string
	// Offset is the byte offset the decoder reported: the byte after the
	// faulting value for encoding/json's errors, the byte it starts at for
	// jsontext's and encoding/json/v2's, and a jsonx error's own Offset.
	Offset int64
}

var _ error = (*DecodeFault)(nil)

type faultPath struct{ segs []segment }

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

// Error renders "<class> at byte <offset>[ in <path>][: want <kind>, got
// <kind>]", the path as Path(nil) writes it and the kinds only when both are
// known and differ.
func (f *DecodeFault) Error() string {
	var b strings.Builder
	if f.Class == nil {
		b.WriteString("jsonx: refused")
	} else {
		b.WriteString(f.Class.Error())
	}
	b.WriteString(" at byte ")
	b.WriteString(strconv.FormatInt(f.Offset, 10))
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
	if f.path == nil {
		return ""
	}
	var b strings.Builder
	for _, s := range f.path.segs {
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

// Fault renders err, a failure decoding into a value of type dst, for a log
// or a third-party body: no document bytes, and a map key as [*] unless
// Path's hook names it. It reads encoding/json/v2's and jsontext's errors
// through their JSONPointer, encoding/json's through UnmarshalTypeError's
// Field, and jsonx's own, and answers false for any other error. That
// includes the bare error, such as a *time.ParseError, that encoding/json
// returns from a type's own decode method; encoding/json/v2 wraps one with
// its path. docs/capped-decoding.md has the path rules.
func Fault(err error, dst reflect.Type) (*DecodeFault, bool) {
	if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		if errors.Is(se, jsonv2.ErrUnknownName) {
			// The pointer ends at the unknown name, which a fold could
			// match to a declared member.
			return &DecodeFault{Class: ErrUnknownField, Offset: se.ByteOffset, path: pointerPath(dst, se.JSONPointer.Parent())}, true
		}
		return &DecodeFault{
			Class: ErrWrongKind, Offset: se.ByteOffset, path: pointerPath(dst, se.JSONPointer),
			Want: wantKind(se.GoType), Got: kindWord(se.JSONKind),
		}, true
	}
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		f := &DecodeFault{Class: ErrMalformed, Offset: se.ByteOffset, path: pointerPath(dst, se.JSONPointer)}
		if errors.Is(se, jsontext.ErrDuplicateName) {
			f.Class = ErrDuplicateKey
		}
		return f, true
	}
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		f := &DecodeFault{Class: ErrWrongKind, Offset: te.Offset, Want: wantKind(te.Type), Got: valueKind(te.Value)}
		if te.Field != "" && te.Struct == structName(dst) {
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

// pointerPath walks p's tokens, each exact, through t.
func pointerPath(t reflect.Type, p jsontext.Pointer) *faultPath {
	w := pathWalk{tokens: slices.Collect(p.Tokens())}
	return &faultPath{segs: w.walk(0, t).segs}
}

// fieldUnescaper undoes the RFC 6901 escapes encoding/json writes in each
// name of a Field.
var fieldUnescaper = strings.NewReplacer("~1", "/", "~0", "~")

// fieldPath walks field, a dot-joined Field split at every dot, through t to
// a value of type at.
func fieldPath(t reflect.Type, field string, at reflect.Type) *faultPath {
	tokens := strings.Split(field, ".")
	for i, tok := range tokens {
		tokens[i] = fieldUnescaper.Replace(tok)
	}
	w := pathWalk{tokens: tokens, dotted: true, at: at, done: map[walkStep]walked{}}
	return &faultPath{segs: w.walk(0, t).segs}
}

// pathWalk resolves one error's tokens against a destination type.
type pathWalk struct {
	// at is the Go type the error names, which a dotted walk must reach.
	at reflect.Type
	// done memoizes each dotted walk from a token under a type, so trying
	// each run of tokens as a declared name stays linear in the tokens.
	done   map[walkStep]walked
	tokens []string
	dotted bool
}

type walkStep struct {
	t reflect.Type
	i int
}

// walked is a walk's segments and how many ways, capped at two, its tokens
// resolve whole; the segments stop at the first token not resolved. A map
// element a dotted walk cannot place counts as one way.
type walked struct {
	segs []segment
	ways int
}

// walk resolves tokens[i:] under t, a dotted walk ending at a value of type
// at.
func (w *pathWalk) walk(i int, t reflect.Type) walked {
	if i == len(w.tokens) {
		if !w.dotted || sameType(t, w.at) {
			return walked{ways: 1}
		}
		return walked{}
	}
	t, ok := through(t)
	if !ok {
		return walked{}
	}
	if w.dotted {
		switch t.Kind() {
		case reflect.Struct:
			return w.dottedMember(i, t)
		case reflect.Map:
			return w.dottedKey(i, t.Elem())
		}
	}
	seg, next, ok := step(t, w.tokens[i])
	if !ok {
		return walked{}
	}
	rest := w.walk(i+1, next)
	return walked{segs: append([]segment{seg}, rest.segs...), ways: rest.ways}
}

// step is the segment one exact token takes under t and the type below it,
// false where t declares none.
func step(t reflect.Type, tok string) (segment, reflect.Type, bool) {
	switch t.Kind() {
	case reflect.Struct:
		name, ft, found := declared(t, tok)
		return segment{kind: segMember, name: name}, ft, found
	case reflect.Slice, reflect.Array:
		n, err := strconv.Atoi(tok)
		if err != nil || n < 0 {
			return segment{}, nil, false
		}
		return segment{kind: segIndex, index: n}, t.Elem(), true
	case reflect.Map:
		return segment{kind: segKey, name: tok}, t.Elem(), true
	default:
		return segment{}, nil, false
	}
}

// rest is w.walk(i, t), memoized.
func (w *pathWalk) rest(i int, t reflect.Type) walked {
	step := walkStep{t, i}
	r, ok := w.done[step]
	if !ok {
		r = w.walk(i, t)
		w.done[step] = r
	}
	return r
}

// dottedMember resolves a member of struct t under a dot-joined Field, where
// a declared name can hold dots: the one run of tokens naming a member whose
// remainder walks to at or, where none does, the one run naming a member.
// Where several do, the path ends before the member. A run is never longer
// than t's most dotted declared name.
func (w *pathWalk) dottedMember(i int, t reflect.Type) walked {
	var reached, named walked
	reaching, found := 0, 0
	last := min(len(w.tokens), i+1+planFor(t).dots)
	for j := i + 1; j <= last && reaching < 2; j++ {
		name, ft, ok := declared(t, strings.Join(w.tokens[i:j], "."))
		if !ok {
			continue
		}
		rest := w.rest(j, ft)
		named = walked{segs: append([]segment{{kind: segMember, name: name}}, rest.segs...), ways: rest.ways}
		found++
		if rest.ways > 0 {
			reached = named
			reaching++
		}
	}
	switch {
	case reaching == 1:
		return reached
	case reaching > 1:
		return walked{ways: 2}
	case found == 1:
		return named
	default:
		return walked{}
	}
}

// dottedKey resolves a map element under a dot-joined Field, which does not
// say where a key holding a dot ends, so a key is never split or read as an
// index. Under a value with no members or elements the key is the rest of
// the Field; under any other value the path ends before the element.
func (w *pathWalk) dottedKey(i int, elem reflect.Type) walked {
	if t, ok := through(elem); ok {
		switch t.Kind() {
		case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
			return walked{ways: 1}
		}
	}
	if !sameType(elem, w.at) {
		return walked{}
	}
	return walked{segs: []segment{{kind: segKey, name: strings.Join(w.tokens[i:], ".")}}, ways: 1}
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

// sameType reports whether t is at, pointers aside on both.
func sameType(t, at reflect.Type) bool {
	return pointee(t) == pointee(at)
}

// declared returns the declared name and type of struct t's field the member
// key fills, by the plan's exact-then-folded match, false where it fills none.
func declared(t reflect.Type, key string) (string, reflect.Type, bool) {
	p := planFor(t)
	if ft, ok := p.exact[key]; ok {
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
