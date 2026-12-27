package jsonx

import (
	"bytes"
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Kind is why [Unmarshal] refused a document. The set only grows.
type Kind string

// The kinds of refusal.
const (
	// Malformed is a document that is not JSON.
	Malformed Kind = "malformed"
	// InvalidUTF8 is a name or a string that is not Unicode text: invalid UTF-8
	// (RFC 8259 section 8.1) or half of a surrogate pair (section 8.2).
	InvalidUTF8 Kind = "invalid_utf8"
	// DuplicateName is a name that comes twice in one object, or two that one map
	// takes for the same key.
	DuplicateName Kind = "duplicate_name"
	// TrailingData is anything but whitespace after the value.
	TrailingData Kind = "trailing_data"
	// UnknownField is a name no struct field takes, under
	// [Limits].RefuseUnknownFields.
	UnknownField Kind = "unknown_field"
	// WrongType is a value its Go type does not take or cannot hold, or one the
	// type's own decode method refused, whose error then lies below the [*Error].
	WrongType Kind = "wrong_type"
	// NullItem is a null in an array of values that cannot be null, under
	// [Limits].RefuseNullItems.
	NullItem Kind = "null_item"
	// TooLong is a document over [Limits].MaxBytes.
	TooLong Kind = "too_long"
	// TooManyElements is one over [Limits].MaxElements.
	TooManyElements Kind = "too_many_elements"
	// TooDeep is one over [Limits].MaxDepth.
	TooDeep Kind = "too_deep"
)

// Error is a refused document. Nothing it prints under any verb is taken from the
// document.
type Error struct {
	quoted **quoted
	// Kind is why the document was refused.
	Kind Kind
	// Want and Got are, for a WrongType, the JSON kind the Go type takes and the
	// one the document sent: "string", "number", "object", "array", "boolean" or
	// "null". Want is "" for a type that decodes itself.
	Want, Got string
	// Offset is the first byte of what was refused, the closing bracket for an
	// array of the wrong length, and -1 where a type's own method
	// handed out an error that does not say where in the document.
	Offset int64
	// Limit is the bound, for the three kinds that begin with Too.
	Limit int
}

// quoted is what can hold text of the document. It lies behind two pointers,
// since fmt prints a copy of an Error field by field and follows one for %s.
type quoted struct {
	cause error
	path  []step
}

func quote(cause error, path []step) **quoted {
	q := &quoted{cause: cause, path: path}
	return &q
}

// step is one step of a path. key marks a map's key, which is document text.
type step struct {
	name string
	key  bool
}

var _ error = (*Error)(nil)

func (e *Error) Error() string {
	s := "jsonx: " + strings.ReplaceAll(string(e.Kind), "_", " ")
	if e.Limit > 0 {
		s += ", over " + strconv.Itoa(e.Limit)
	}
	if e.Kind != TooLong && e.Offset >= 0 {
		s += " at byte " + strconv.FormatInt(e.Offset, 10)
	}
	if p := e.Path(nil); p != "" {
		s += " in " + p
	}
	if e.Want != "" && e.Got != "" && e.Want != e.Got {
		s += ": want " + e.Want + ", got " + e.Got
	}
	return s
}

// Unwrap returns, for a WrongType, what a type's own decode method or Go's parser
// said of the value, such as strconv.ErrRange, and nil where the JSON kind did not
// fit. Its text can quote the document.
func (e *Error) Unwrap() error {
	if e.quoted == nil {
		return nil
	}
	return (*e.quoted).cause
}

// Path is where the refused value lies, such as "items[2].tags[*]", by the names
// the Go types declare. A map's key is document text and reads [*], unless show,
// where not nil, answers a text for it; false from show ends the path there. The
// path of an unknown field is the object that holds it. The path ends above a field
// tagged case:ignore and above a type that decodes itself.
func (e *Error) Path(show func(key string) (string, bool)) string {
	if e.quoted == nil {
		return ""
	}
	var b strings.Builder
	for _, s := range (*e.quoted).path {
		switch {
		case s.key:
			name := "*"
			if show != nil {
				var ok bool
				if name, ok = show(s.name); !ok {
					return b.String()
				}
			}
			b.WriteString("[" + name + "]")
		case b.Len() > 0 && !strings.HasPrefix(s.name, "["):
			b.WriteString("." + s.name)
		default:
			b.WriteString(s.name)
		}
	}
	return b.String()
}

// newError places err, the refusal of data by a decode into a root. It takes a
// place only from its own walk through data, since the method of a type can hand
// out the error of another document as if it were the decoder's.
func newError(data []byte, root reflect.Type, err error) *Error {
	if e := brokenText(data, root); e != nil {
		return e
	}
	e := &Error{Kind: WrongType, Offset: -1, quoted: quote(err, nil)}
	if syntax, ok := errors.AsType[*jsontext.SyntacticError](err); ok && errors.Is(syntax, jsontext.ErrDuplicateName) {
		// data repeats no name, so one map took two for the same key.
		dec, _ := at(data, syntax.ByteOffset)
		if in, n := dec.StackIndex(dec.StackDepth()); in == '{' && n%2 == 1 && dec.StackPointer() == syntax.JSONPointer {
			e = &Error{Kind: DuplicateName, Offset: syntax.ByteOffset, quoted: quote(nil, pathTo(root, dec, syntax.JSONPointer))}
		}
		return e
	}
	se, ok := errors.AsType[*jsonv2.SemanticError](err)
	if !ok {
		return e
	}
	dec, _ := at(data, se.ByteOffset)
	if dec.StackPointer() != se.JSONPointer {
		return e
	}
	e.Offset = se.ByteOffset
	var cause error
	switch {
	case errors.Is(se, jsonv2.ErrUnknownName):
		e.Kind = UnknownField
	case errors.Is(se, errNullItem):
		e.Kind = NullItem
	default:
		cause = se.Err
		e.Want, e.Got = wantKind(se.GoType), kindWord(se.JSONKind)
	}
	e.quoted = quote(cause, pathTo(root, dec, se.JSONPointer))
	return e
}

// brokenText is the refusal of data for its grammar, its text or a name twice in
// one object, nil where it has no such fault.
func brokenText(data []byte, root reflect.Type) *Error {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	_, err := dec.ReadToken()
	if errors.Is(err, io.EOF) {
		return &Error{Kind: Malformed, Offset: int64(len(data))} // there is no value
	}
	for err == nil {
		_, err = dec.ReadToken()
	}
	fault, ok := errors.AsType[*jsontext.SyntacticError](err)
	if !ok {
		return nil // read to its end
	}
	e := &Error{Kind: Malformed, Offset: fault.ByteOffset, quoted: quote(nil, pathTo(root, dec, fault.JSONPointer))}
	switch _, stop := at(data, fault.ByteOffset); {
	case errors.Is(fault, jsontext.ErrDuplicateName):
		e.Kind = DuplicateName
	case errors.Is(fault, io.ErrUnexpectedEOF): // cut off, be it in the middle of a character
	case stop == nil || stop.ByteOffset > fault.ByteOffset:
		e.Kind = InvalidUTF8 // it reads on there once such text is let through
	}
	return e
}

// at is a reader that has just read the token at offset, and the fault that
// stopped it before that. It lets a broken text and a name twice pass.
func at(data []byte, offset int64) (*jsontext.Decoder, *jsontext.SyntacticError) {
	dec := lenient(data)
	for dec.InputOffset() <= offset {
		if _, err := dec.ReadToken(); err != nil {
			stop, _ := errors.AsType[*jsontext.SyntacticError](err)
			return dec, stop
		}
	}
	return dec, nil
}

// pathTo is p, a place in the document that dec has read up to there, by the
// names the types below root declare. It ends where the document and the types
// part, since what follows is document text.
func pathTo(root reflect.Type, dec *jsontext.Decoder, p jsontext.Pointer) (steps []step) {
	t, level := root, 0
	for tok := range p.Tokens() {
		level++
		if t = pointee(t); decodesItself(t) || level > dec.StackDepth() {
			return steps
		}
		in, _ := dec.StackIndex(level)
		switch kind := t.Kind(); {
		case in == '{' && kind == reflect.Struct:
			field, ok := member(t, tok)
			if !ok {
				return steps
			}
			steps, t = append(steps, step{name: tok}), field
			continue
		case in == '{' && kind == reflect.Map:
			steps = append(steps, step{name: tok, key: true})
		case in == '[' && (kind == reflect.Slice || kind == reflect.Array):
			steps = append(steps, step{name: "[" + tok + "]"})
		default:
			return steps
		}
		t = t.Elem()
	}
	return steps
}

// member is the type of the field of struct t that takes the member name, by the
// rule of encoding/json/v2: the shallowest one, of several at one depth the one
// that a tag names so, and none where that does not settle it.
func member(t reflect.Type, name string) (reflect.Type, bool) {
	seen := map[reflect.Type]bool{t: true}
	for level := []reflect.Type{t}; len(level) > 0; {
		tagged, plain, deeper := claims(level, name)
		switch {
		case len(tagged) == 1:
			return tagged[0], true
		case len(tagged) == 0 && len(plain) == 1:
			return plain[0], true
		case len(tagged)+len(plain) > 0:
			return nil, false
		}
		// A type that two fields of one depth embed stands there twice, so its
		// names settle nothing. One of an earlier depth has had its turn.
		level = slices.DeleteFunc(deeper, func(s reflect.Type) bool { return seen[s] || s.Kind() != reflect.Struct })
		for _, s := range level {
			seen[s] = true
		}
	}
	return nil, false
}

// claims are the types of the fields of one depth that a tag names name and that
// are called so without one, and the types that stand one depth below.
func claims(level []reflect.Type, name string) (tagged, plain, deeper []reflect.Type) {
	for _, s := range level {
		for f := range s.Fields() {
			switch declared, kind := nameOf(&f); {
			case kind == ignored:
			case kind == embeds:
				deeper = append(deeper, pointee(f.Type))
			case declared == name:
				tagged = append(tagged, f.Type)
			case declared == "" && f.Name == name:
				plain = append(plain, f.Type)
			}
		}
	}
	return tagged, plain, deeper
}

// fieldKind is what a struct's field is to a JSON object.
type fieldKind int

const (
	takesMember fieldKind = iota
	embeds                // its own fields stand in its place
	ignored
)

// nameOf is the name that f's tag gives it, "" for none, and what f is.
func nameOf(f *reflect.StructField) (string, fieldKind) {
	tag := f.Tag.Get("json")
	if tag == "-" || !f.IsExported() && !f.Anonymous {
		return "", ignored
	}
	name, options, _ := strings.Cut(tag, ",")
	if f.Anonymous && name == "" && pointee(f.Type).Kind() == reflect.Struct || slices.Contains(strings.Split(options, ","), "embed") {
		return "", embeds
	}
	return name, takesMember
}

func pointee(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

var (
	jsonMethods = []reflect.Type{reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[jsonv2.UnmarshalerFrom]()}
	textMethods = []reflect.Type{reflect.TypeFor[encoding.TextUnmarshaler]()}
)

// decodesItself reports a type that a method of its own decodes.
func decodesItself(t reflect.Type) bool { return hasAny(t, jsonMethods) || hasAny(t, textMethods) }

func hasAny(t reflect.Type, methods []reflect.Type) bool {
	for _, m := range methods {
		if t.Implements(m) || reflect.PointerTo(t).Implements(m) {
			return true
		}
	}
	return false
}

const kindString = "string"

// wantKind is the JSON kind a value of t decodes from, "" where t decodes itself
// or takes any.
func wantKind(t reflect.Type) string {
	if t == nil {
		return ""
	}
	if t = pointee(t); decodesItself(t) {
		return ""
	}
	switch t.Kind() {
	case reflect.String:
		return kindString
	case reflect.Bool:
		return "boolean"
	case reflect.Struct, reflect.Map:
		return "object"
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return kindString // base64
		}
		return "array"
	case reflect.Interface:
		return ""
	}
	return "number"
}

func kindWord(k jsontext.Kind) string {
	switch k {
	case 'n':
		return "null"
	case 't', 'f':
		return "boolean"
	case '"':
		return kindString
	case '0':
		return "number"
	case '{':
		return "object"
	case '[':
		return "array"
	}
	return ""
}

// Reason identifies which policy gate rejected a value. Consumers that
// wrap a *ParseError with their own message can switch on it.
type Reason string

// The rejection reasons a ParseError can carry, one per Policy gate.
const (
	// ReasonEmptyInput rejects zero-length input.
	ReasonEmptyInput Reason = "empty input"
	// ReasonNull rejects the JSON null literal.
	ReasonNull Reason = "json null"
	// ReasonEmptyString rejects `""`.
	ReasonEmptyString Reason = "empty string"
	// ReasonMalformedString rejects an invalid JSON string token.
	ReasonMalformedString Reason = "malformed string"
	// ReasonNonNumericString rejects string content that is not a
	// decimal number.
	ReasonNonNumericString Reason = "non-numeric string"
	// ReasonOtherShape rejects objects, arrays, booleans, and invalid
	// tokens.
	ReasonOtherShape Reason = "non-number JSON shape"
	// ReasonPaddedString rejects whitespace-padded numeric string
	// content.
	ReasonPaddedString Reason = "whitespace-padded string"
	// ReasonFloatForm rejects float-syntax literals.
	ReasonFloatForm Reason = "float form"
	// ReasonFractional rejects non-integral values.
	ReasonFractional Reason = "fractional value"
	// ReasonOutOfRange rejects values outside the policy's range,
	// including int64 overflows.
	ReasonOutOfRange Reason = "out of range"
)

// ParseError reports a value rejected by a Policy: which gate fired
// (Reason) and the full syntactic Facts. It carries no input bytes. Match it
// with errors.As.
type ParseError struct {
	// Reason names the policy gate that rejected the value.
	Reason Reason
	// Facts carries the full classification of the rejected value.
	Facts Facts
}

var _ error = (*ParseError)(nil)

// Error implements error with a stable, greppable shape: `jsonx: <reason>`.
func (e *ParseError) Error() string {
	return "jsonx: " + string(e.Reason)
}
