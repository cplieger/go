package jsonx

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
)

// Unmarshal decodes one whole JSON value from data into v under lim, bounding the
// bytes, the elements at every depth, the nesting depth and anything after the
// value; docs/capped-decoding.md has every rule and the error vocabulary. v must
// be a non-nil pointer ([ErrNoDestination]), nothing is built into it unless the
// whole document passes, and on success *v is REPLACED by a copy, so a type whose
// UnmarshalJSON keeps its own address decodes through a pointer: var p *T;
// Unmarshal(data, &p, lim). An object repeating a key folded case-insensitively is
// [ErrDuplicateKey], a map included, since a struct field takes either spelling.
func Unmarshal(data []byte, v any, lim Limits) error {
	dst := reflect.ValueOf(v)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return ErrNoDestination
	}
	lim, err := lim.resolve()
	if err != nil {
		return err
	}
	if len(data) > lim.MaxBytes {
		return &LimitError{Kind: KindBytes, Limit: lim.MaxBytes}
	}
	if err := applyBounds(data, lim); err != nil {
		return err
	}
	// The decode runs into fresh storage and is assigned afterwards, which is
	// what makes every refusal leave the caller's destination untouched, a nil
	// map or slice it points at included.
	fresh := reflect.New(dst.Type().Elem())
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(fresh.Interface()); err != nil {
		return err
	}
	dst.Elem().Set(fresh.Elem())
	return nil
}

// applyBounds walks data as a token stream, applying every bound and the
// duplicate-key rule before any value is built, so a refusal costs the walk
// alone. It runs on jsontext rather than encoding/json's own tokenizer because
// ReadToken returns a struct: a v1 Token is an any, which allocates a Go value
// for every string value this walk never reads.
func applyBounds(data []byte, lim Limits) error {
	return newBounder(data, lim).run()
}

func newBounder(data []byte, lim Limits) *bounder {
	// Both allowances hand the question to a stricter owner: duplicate names
	// are the fold check below, which refuses more than RFC uniqueness does,
	// and invalid UTF-8 is what the decode half will replace with U+FFFD.
	return &bounder{
		dec: jsontext.NewDecoder(bytes.NewReader(data),
			jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)),
		data: data,
		lim:  lim,
	}
}

// bounder is one counting walk over one document.
type bounder struct {
	dec *jsontext.Decoder
	// stack holds one frame per open container and is retained past a pop, so
	// a run of small sibling containers reuses one fold set per depth level
	// rather than allocating one per container.
	stack    []boundFrame
	data     []byte
	lim      Limits
	elements int
	depth    int
}

// boundFrame is one open container's state.
type boundFrame struct {
	// seen holds the fold-canonicalized names of this container's members.
	seen       map[string]struct{}
	object     bool
	expectName bool
}

// run walks to the end of the first top-level value, then hands the rest of
// the input to end.
func (b *bounder) run() error {
	for {
		tok, err := b.dec.ReadToken()
		if err != nil {
			return b.malformed()
		}
		if err := b.token(tok); err != nil {
			return err
		}
		if b.depth == 0 {
			return b.end()
		}
	}
}

// token applies the bounds for one token. A container opener is itself a value
// in its parent, so it is charged before its frame is pushed: charging only
// non-delimiter tokens would count an array of empty objects as one element
// however long it is.
func (b *bounder) token(tok jsontext.Token) error {
	switch k := tok.Kind(); k {
	case '{', '[':
		if err := b.element(); err != nil {
			return err
		}
		return b.push(k == '{')
	case '}', ']':
		b.depth--
		b.valueDone()
		return nil
	}
	if f := b.open(); f != nil && f.object && f.expectName {
		return b.name(tok)
	}
	if err := b.element(); err != nil {
		return err
	}
	b.valueDone()
	return nil
}

// end refuses anything but JSON whitespace after the first top-level value, as
// json.Unmarshal does. The suffix is scanned as bytes, not tokenized, so a
// second value and garbage are the same refusal and no suffix is parsed; the
// check lives in this pass so the refusal lands before anything is built.
func (b *bounder) end() error {
	if len(bytes.TrimLeft(b.data[b.dec.InputOffset():], jsonWhitespace)) > 0 {
		return ErrTrailingData
	}
	return nil
}

// element charges one array element. An object member is charged at its name
// instead, and a top-level value is an element of nothing.
func (b *bounder) element() error {
	if f := b.open(); f == nil || f.object {
		return nil
	}
	return b.charge()
}

// name charges one object member and refuses the first repeat of a key.
// Matching is folded, not exact, because json.Unmarshal matches struct fields
// case-insensitively: two names that fold together are one field at the
// destination, and nothing downstream can tell which occurrence won.
func (b *bounder) name(tok jsontext.Token) error {
	if err := b.charge(); err != nil {
		return err
	}
	f := b.open()
	f.expectName = false
	key := tok.String()
	folded := foldKey(key)
	if _, dup := f.seen[folded]; dup {
		return fmt.Errorf("%w: %q", ErrDuplicateKey, keySnippet(key))
	}
	if f.seen == nil {
		f.seen = make(map[string]struct{})
	}
	f.seen[folded] = struct{}{}
	return nil
}

// charge counts one element against the bound, checked after the increment so
// that MaxElements itself passes and one more fails.
func (b *bounder) charge() error {
	b.elements++
	if b.elements > b.lim.MaxElements {
		return b.limit(KindElements, b.lim.MaxElements)
	}
	return nil
}

// maxReusedSeen is the widest fold set a frame keeps for its next container.
// clear walks a map's table directory, which a wide set keeps after it is
// emptied, so a kept wide set would charge every later small sibling at that
// depth a walk sized by the wide one, not by its own few names.
const maxReusedSeen = 64

// push opens a container frame, refusing the one that would exceed MaxDepth so
// that exactly MaxDepth containers can nest.
func (b *bounder) push(object bool) error {
	if b.depth >= b.lim.MaxDepth {
		return b.limit(KindDepth, b.lim.MaxDepth)
	}
	if b.depth == len(b.stack) {
		b.stack = append(b.stack, boundFrame{})
	}
	f := &b.stack[b.depth]
	f.object = object
	f.expectName = object
	if len(f.seen) > maxReusedSeen {
		f.seen = nil
	} else {
		clear(f.seen)
	}
	b.depth++
	return nil
}

// open returns the innermost open container's frame, or nil at the top level.
func (b *bounder) open() *boundFrame {
	if b.depth == 0 {
		return nil
	}
	return &b.stack[b.depth-1]
}

// valueDone re-arms the enclosing object for its next name, so a string in
// name position is never charged as a value or folded as one.
func (b *bounder) valueDone() {
	if f := b.open(); f != nil && f.object {
		f.expectName = true
	}
}

// limit builds a bound rejection stamped with the offset reached so far.
func (b *bounder) limit(kind Kind, n int) error {
	return &LimitError{Kind: kind, Limit: n, Offset: int(b.dec.InputOffset())}
}

// malformed translates any tokenizer error. Its offset is where the last
// complete token ends, at or before the fault: the fault's own position lives
// only in jsontext.SyntacticError, whose contents are documented as subject to
// change and whose text quotes document bytes on their way to a log line.
func (b *bounder) malformed() error {
	return fmt.Errorf("%w: last complete token ends at byte %d", ErrMalformed, b.dec.InputOffset())
}
