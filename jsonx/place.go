package jsonx

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"strings"
)

// decodeError is a refusal from Unmarshal's decode. It reads and unwraps as
// the decoder's own error; root is the type decoded into and at, nil unless
// place proved it, where in the document the refusal lies. Every field is
// behind a pointer or an interface, so fmt's %#v prints no document text.
type decodeError struct {
	err  error
	root reflect.Type
	at   *placement
}

// placement is a refused value's pointer in the whole document and the
// offset of the byte after its token.
type placement struct {
	pointer jsontext.Pointer
	offset  int64
}

func (e *decodeError) Error() string { return e.err.Error() }

// Unwrap returns the decoder's error.
func (e *decodeError) Unwrap() error { return e.err }

// refusal wraps err, the decode's refusal of data into a value of type root.
func refusal(data []byte, root reflect.Type, err error) error {
	e := &decodeError{err: err, root: root}
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		e.at = place(data, root, te)
	}
	return e
}

// fault renders e for dst. The error's own coordinates can be relative to a
// value that decoded itself, so only a placement made for dst itself gives a
// path and an offset; Offset is -1 otherwise.
func (e *decodeError) fault(dst reflect.Type) (*DecodeFault, bool) {
	f, ok := fault(e.err, nil)
	if !ok {
		return nil, false
	}
	f.Offset = -1
	if e.at != nil && e.root == dst {
		f.path, f.Offset = pointerPath(dst, e.at.pointer, false), e.at.offset
	}
	return f, true
}

// place locates te, the decode's refusal of data into a value of type root,
// or answers nil. A method decoding its own value returns an error relative
// to that value, which encoding/json labels as its own, so te is placed only
// when no value of data reaches a type that decodes itself outside
// fixedDecoders or a member the plans cannot resolve, and only at the one
// token ending where te.Offset points, counted from the value's first byte,
// whose pointer is te.Field. It runs on refusal alone.
func place(data []byte, root reflect.Type, te *json.UnmarshalTypeError) *placement {
	w := placeWalk{
		dec:    newTokenizer(data, false),
		te:     te,
		target: int64(len(data)-len(bytes.TrimLeft(data, jsonWhitespace))) + te.Offset,
	}
	for {
		f := w.open()
		if f != nil && f.object && f.name && w.dec.PeekKind() == '"' {
			if !w.member(f) {
				return nil
			}
			continue
		}
		tok, err := w.dec.ReadToken()
		if err != nil {
			return nil
		}
		switch k := tok.Kind(); k {
		case '}', ']':
			w.stack = w.stack[:len(w.stack)-1]
		default:
			dest, free := root, false
			if f != nil {
				dest, free = f.next, f.free || f.skip
			}
			if !free && dispatches(dest) || !w.check(false) {
				return nil
			}
			if k == '{' || k == '[' {
				if !w.push(dest, free, k == '{') {
					return nil
				}
				continue
			}
		}
		top := w.open()
		if top == nil {
			return w.at
		}
		top.name = top.object
	}
}

// placeWalk is place's walk over one refused document.
type placeWalk struct {
	dec    *jsontext.Decoder
	te     *json.UnmarshalTypeError
	at     *placement
	stack  []placeFrame
	target int64
}

// placeFrame is one open container. It is free when no decode below it can
// run a method other than a fixedDecoders one, and skip marks a member the
// decoder skips.
type placeFrame struct {
	plan                     *plan
	next                     reflect.Type
	free, skip, object, name bool
}

func (w *placeWalk) open() *placeFrame {
	if len(w.stack) == 0 {
		return nil
	}
	return &w.stack[len(w.stack)-1]
}

// member reads one member name and resolves its value's destination, false
// where the plan cannot say which field it fills.
func (w *placeWalk) member(f *placeFrame) bool {
	tok, err := w.dec.ReadToken()
	if err != nil {
		return false
	}
	f.name = false
	if !f.free {
		key := tok.String()
		seen := key
		if f.plan.canon != nil {
			seen = f.plan.canon(key)
		}
		f.next = f.plan.member(key, seen)
		f.skip = f.next == nil
		if f.skip && !f.plan.unknown(key, seen) {
			return false
		}
	}
	return w.check(true)
}

// push opens a container decoded into dest. Below a free frame, a skipped
// member, a self-contained type, the fixedDecoders included, or a container
// dest's kind does not take, an interface's included, no decode can run a
// method; any other frame needs a struct plan that follows every tag and a
// map key that does not decode itself.
func (w *placeWalk) push(dest reflect.Type, free, object bool) bool {
	if u := pointee(dest); !free {
		free = selfContained(u) || !takes(u.Kind(), object)
		if !free && u.Kind() == reflect.Map && dispatches(u.Key()) {
			return false
		}
	}
	p := planFor(dest)
	if !free && p.vague {
		return false
	}
	w.stack = append(w.stack, placeFrame{plan: p, next: p.elem, free: free, object: object, name: object})
	return true
}

// takes reports whether a value of kind k decodes from an object, or from an
// array when object is false. encoding/json refuses any other container
// whole and skips it, and an interface's value takes its default decode.
func takes(k reflect.Kind, object bool) bool {
	if object {
		return k == reflect.Struct || k == reflect.Map
	}
	return k == reflect.Slice || k == reflect.Array
}

// check places te at the token just read when it ends at the target: at
// its pointer, or at the map holding it for a member name, which only a
// map's key type refuses. Any other token there is not te's, so the walk
// stops.
func (w *placeWalk) check(name bool) bool {
	if w.dec.InputOffset() != w.target {
		return true
	}
	p := w.dec.StackPointer()
	if strings.ReplaceAll(strings.TrimPrefix(string(p), "/"), "/", ".") != w.te.Field {
		return false
	}
	if name {
		p = p.Parent()
	}
	w.at = &placement{pointer: p, offset: w.target}
	return true
}

// dispatches reports a destination whose decode can run a method other than
// a fixedDecoders one, or that no value decodes into.
func dispatches(t reflect.Type) bool {
	u := pointee(t)
	return u == nil || decodesItself(u) && !fixedDecoders[u]
}
