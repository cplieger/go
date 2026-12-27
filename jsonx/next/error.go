package next

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"strconv"
	"strings"
)

// Kind is why Unmarshal refused a document.
type Kind string

// The kinds of refusal.
const (
	Malformed       Kind = "malformed"
	InvalidUTF8     Kind = "invalid_utf8"
	DuplicateName   Kind = "duplicate_name"
	TrailingData    Kind = "trailing_data"
	UnknownField    Kind = "unknown_field"
	WrongType       Kind = "wrong_type" // a value its Go type does not take or cannot hold
	TooLong         Kind = "too_long"
	TooManyElements Kind = "too_many_elements"
	TooDeep         Kind = "too_deep"
)

// Error is a refused document. Its text names the kind and the place and holds
// nothing of the document.
type Error struct {
	cause  error
	Kind   Kind
	path   []step
	Offset int64 // of the first byte of the refused value or name
	Limit  int   // the bound, for the three Too kinds
}

type step struct {
	name string
	key  bool // a map's key, which is document text
}

func (e *Error) Error() string {
	s := "jsonx: " + strings.ReplaceAll(string(e.Kind), "_", " ") + " at byte " + strconv.FormatInt(e.Offset, 10)
	if p := e.Path(nil); p != "" {
		s += " in " + p
	}
	return s
}

// Unwrap returns the error of the app's own decode method where one refused the
// value. Its text can quote the document.
func (e *Error) Unwrap() error { return e.cause }

// Path is where the refused value lies, such as "items[2].tags[*]", by the names
// the Go types declare. A map's key is document text, so it reads [*] unless
// show, when not nil, answers a text for it.
func (e *Error) Path(show func(key string) (string, bool)) string {
	var b strings.Builder
	for _, s := range e.path {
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
		case s.name[0] == '[':
			b.WriteString(s.name)
		default:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.name)
		}
	}
	return b.String()
}

// newError places err, the refusal of data by a decode into a root.
func newError(data []byte, root reflect.Type, err error) *Error {
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		e := &Error{Kind: Malformed, Offset: se.ByteOffset, path: pathTo(root, se.JSONPointer)}
		switch {
		case errors.Is(se, jsontext.ErrDuplicateName):
			e.Kind = DuplicateName
		case readsLenient(data, se.ByteOffset):
			e.Kind = InvalidUTF8
		}
		return e
	}
	se, ok := errors.AsType[*jsonv2.SemanticError](err)
	if !ok {
		return &Error{Kind: WrongType, cause: err}
	}
	e := &Error{Kind: WrongType, Offset: se.ByteOffset, path: pathTo(root, se.JSONPointer), cause: se.Err}
	if errors.Is(se, jsonv2.ErrUnknownName) {
		e.Kind, e.cause = UnknownField, nil
	}
	return e
}

// readsLenient reports whether the document reads past offset once invalid text
// is let through.
func readsLenient(data []byte, offset int64) bool {
	dec := lenient(data)
	for dec.InputOffset() <= offset {
		if _, err := dec.ReadToken(); err != nil {
			return false
		}
	}
	return true
}

// pathTo is p by the names that the types below root declare. It ends before a
// token no type declares, since that is document text.
func pathTo(root reflect.Type, p jsontext.Pointer) (steps []step) {
	t := root
	for tok := range p.Tokens() {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		switch t.Kind() {
		case reflect.Struct:
			f, ok := member(t, tok)
			if !ok {
				return steps
			}
			steps = append(steps, step{name: tok})
			t = f
			continue
		case reflect.Map:
			steps = append(steps, step{name: tok, key: true})
		case reflect.Slice, reflect.Array:
			steps = append(steps, step{name: "[" + tok + "]"})
		default:
			return steps
		}
		t = t.Elem()
	}
	return steps
}

// member is the type of the field that takes the member name of a struct t, the
// shallowest where embedding gives several.
func member(t reflect.Type, name string) (found reflect.Type, ok bool) {
	depth := 0
	for _, f := range reflect.VisibleFields(t) {
		tag := f.Tag.Get("json")
		declared, _, _ := strings.Cut(tag, ",")
		if declared == "" {
			declared = f.Name
		}
		if declared == name && f.IsExported() && tag != "-" && (!ok || len(f.Index) < depth) {
			found, ok, depth = f.Type, true, len(f.Index)
		}
	}
	return found, ok
}
