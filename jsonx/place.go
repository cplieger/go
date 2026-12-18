package jsonx

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"strings"
)

// ValueError is a failure of [Unmarshal]'s decode: a value its Go type
// refuses, by encoding/json's kind or range check or by the type's own decode
// method. Its text is that error's, which can quote the document, and Unwrap
// returns it. jsonx's own refusals of the document are never a ValueError.
// Only Unmarshal builds one: the zero ValueError is no failure.
type ValueError struct {
	// err and at can hold document text, so both are boxed: no verb prints
	// more of the document than Error does.
	err *box[error]
	// root is the type decoded into and at, nil unless place proved it, where
	// in the document the refusal lies.
	root reflect.Type
	at   *box[placement]
}

// placement is a refused value's pointer in the whole document and the
// offset of the byte after its token.
type placement struct {
	pointer jsontext.Pointer
	offset  int64
}

// Error is the decoder's or the method's error text, or a fixed text for the
// zero ValueError.
func (e *ValueError) Error() string {
	if err := e.err.get(); err != nil {
		return err.Error()
	}
	return "jsonx: no decode failure"
}

// Unwrap returns the decoder's or the method's error.
func (e *ValueError) Unwrap() error { return e.err.get() }

// refusal wraps err, the decode's refusal of data into a value of type root.
func refusal(data []byte, root reflect.Type, err error) error {
	e := &ValueError{err: boxOf(err), root: root}
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		e.at = place(data, root, te)
	}
	return e
}

// fault renders e for dst. The error's own coordinates can be relative to a
// value that decoded itself, so only a placement made for dst's type,
// pointers aside on both, gives a path and an offset; Offset is -1
// otherwise.
func (e *ValueError) fault(dst reflect.Type) (*DecodeFault, bool) {
	f, ok := fault(e.err.get(), nil)
	if !ok {
		return nil, false
	}
	f.Offset = -1
	if e.at != nil && sameType(e.root, dst) {
		at := e.at.get()
		f.path, f.Offset = pointerPath(dst, at.pointer, false), at.offset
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
func place(data []byte, root reflect.Type, te *json.UnmarshalTypeError) *box[placement] {
	w := placeWalk{
		dec:    newTokenizer(data, false),
		te:     te,
		root:   root,
		target: int64(len(data)-len(bytes.TrimLeft(data, jsonWhitespace))) + te.Offset,
	}
	for {
		done, ok := w.step()
		switch {
		case !ok:
			return nil
		case done:
			return w.at
		}
	}
}

// placeWalk is place's walk over one refused document.
type placeWalk struct {
	dec    *jsontext.Decoder
	te     *json.UnmarshalTypeError
	root   reflect.Type
	at     *box[placement]
	stack  []placeFrame
	target int64
}

// step reads one token, false where the refusal is not proven te's, and
// done once the top-level value has ended.
func (w *placeWalk) step() (done, ok bool) {
	f := w.open()
	if f != nil && f.object && f.name && w.dec.PeekKind() == '"' {
		return false, w.member(f)
	}
	tok, err := w.dec.ReadToken()
	if err != nil {
		return false, false
	}
	if k := tok.Kind(); f != nil && !f.object && k != ']' {
		f.index++
	}
	switch k := tok.Kind(); k {
	case '}', ']':
		w.stack = w.stack[:len(w.stack)-1]
	case '{', '[':
		return false, w.value(f) && w.push(f, k == '{')
	default:
		if !w.value(f) {
			return false, false
		}
	}
	top := w.open()
	if top == nil {
		return true, true
	}
	top.name = top.object
	return false, true
}

// dest is the destination of the value just read in frame f, nil at the
// top level, and whether no method can run below it: an element past a Go
// array's length is skipped unread.
func (w *placeWalk) dest(f *placeFrame) (reflect.Type, bool) {
	if f == nil {
		return w.root, false
	}
	return f.next, f.free || f.skip || f.plan.array && f.index > f.plan.arrayLen
}

// value checks the value token just read in frame f.
func (w *placeWalk) value(f *placeFrame) bool {
	dest, free := w.dest(f)
	return (free || !dispatches(dest)) && w.check(false)
}

// placeFrame is one open container. It is free when no decode below it can
// run a method other than a fixedDecoders one, and skip marks a member the
// decoder skips.
type placeFrame struct {
	plan *plan
	next reflect.Type
	// index counts an array's elements so far.
	index                    int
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

// push opens the container just read in frame f. Below a free frame, a
// skipped member, a self-contained type, the fixedDecoders included, or a
// container its type's kind does not take, an interface's included, no
// decode can run a method; any other frame needs a struct plan that follows
// every tag and a map key that decodes itself only as a fixedDecoders one.
func (w *placeWalk) push(f *placeFrame, object bool) bool {
	dest, free := w.dest(f)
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
	w.at = boxOf(placement{pointer: p, offset: w.target})
	return true
}

// dispatches reports a destination whose decode can run a method other than
// a fixedDecoders one, or that no value decodes into.
func dispatches(t reflect.Type) bool {
	u := pointee(t)
	return u == nil || decodesItself(u) && !fixedDecoders[u]
}
