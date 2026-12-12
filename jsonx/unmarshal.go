package jsonx

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"unicode"
	"unicode/utf8"
)

// Unmarshal decodes one JSON value from data into v under lim, bounding the bytes,
// the elements at every depth, the nesting depth and anything after the value. v is
// a non-nil pointer ([ErrNoDestination]); nothing is built unless the document
// passes, then *v is REPLACED by a copy, so a type whose UnmarshalJSON keeps its own
// address decodes through a pointer. A key repeated case-insensitively into a struct,
// exactly into a string map or by value into a numeric map is [ErrDuplicateKey];
// invalid UTF-8, a lone surrogate or a lim.RefuseNoncharacters noncharacter is
// [ErrInvalidUTF8]. A positioned refusal is an [*OffsetError]. See docs/capped-decoding.md.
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
	if err := applyBounds(data, lim, dst.Type().Elem()); err != nil {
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

// applyBounds walks data as a token stream, applying every bound, the text
// rule and the duplicate-key rule before any value is built, so a refusal costs the walk
// alone. It runs on jsontext rather than encoding/json's own tokenizer because
// ReadToken returns a struct: a v1 Token is an any, which allocates a Go value
// for every string value this walk never reads.
func applyBounds(data []byte, lim Limits, dst reflect.Type) error {
	return newBounder(data, lim, dst).run()
}

func newBounder(data []byte, lim Limits, dst reflect.Type) *bounder {
	return &bounder{dec: newTokenizer(data, false), data: data, lim: lim, root: dst}
}

// newTokenizer allows duplicate names because the bounder's own key rule
// refuses at least what RFC uniqueness does.
func newTokenizer(data []byte, allowInvalidUTF8 bool) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(data),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(allowInvalidUTF8))
}

// bounder is one counting walk over one document.
type bounder struct {
	dec *jsontext.Decoder
	// stack holds one frame per open container and is retained past a pop, so
	// a run of small sibling containers reuses one name set per depth level
	// rather than allocating one per container.
	stack []boundFrame
	// root is the destination type of the top-level value.
	root reflect.Type
	data []byte
	// text holds the last unescaped string, reused across strings.
	text     []byte
	lim      Limits
	elements int
	depth    int
	// reads counts the tokens read so far, which readFault replays.
	reads int
}

// boundFrame is one open container's state.
type boundFrame struct {
	// seen holds this object's member names as its plan compares them.
	seen map[string]struct{}
	plan *plan
	// next is the destination type of the member or element being read, nil
	// where the walk cannot resolve one.
	next reflect.Type
	// index counts an array's elements so far.
	index int
	// judged is false below an element a Go array destination has no room
	// for, which json.Unmarshal skips unread.
	judged     bool
	object     bool
	expectName bool
}

// run walks to the end of the first top-level value, then hands the rest of
// the input to end.
func (b *bounder) run() error {
	for {
		if err := b.step(); err != nil {
			return err
		}
		if b.depth == 0 {
			return b.end()
		}
	}
}

// step reads one token. A string is read as its raw value, which borrows the
// decoder's buffer, because Token.String copies every string it returns.
func (b *bounder) step() error {
	if b.dec.PeekKind() == '"' {
		raw, err := b.dec.ReadValue()
		if err != nil {
			return b.readFault()
		}
		b.reads++
		return b.str(raw)
	}
	tok, err := b.dec.ReadToken()
	if err != nil {
		return b.readFault()
	}
	b.reads++
	return b.token(tok)
}

// str applies the text rule and the bounds for one string, a name or a value.
// A value is unescaped only for the noncharacter check, which is all it is
// read for.
func (b *bounder) str(raw jsontext.Value) error {
	start := int(b.dec.InputOffset()) - len(raw)
	text := raw[1 : len(raw)-1]
	if b.lim.RefuseNoncharacters || b.isName() {
		if bytes.IndexByte(text, '\\') >= 0 {
			// ReadValue has validated raw, so the unquote cannot fail.
			b.text, _ = jsontext.AppendUnquote(b.text[:0], raw)
			text = b.text
		}
	}
	if b.lim.RefuseNoncharacters && hasNoncharacter(text) {
		return invalidText(start, start)
	}
	if b.isName() {
		return b.name(string(text), start)
	}
	if err := b.element(); err != nil {
		return err
	}
	b.valueDone()
	return nil
}

// isName reports whether the next string is an object member's name.
func (b *bounder) isName() bool {
	f := b.open()
	return f != nil && f.object && f.expectName
}

// hasNoncharacter reports a Unicode noncharacter in valid UTF-8 text, which
// jsontext accepts raw and escaped. Every noncharacter is at or above U+FDD0,
// which keeps the table lookup off the common path.
func hasNoncharacter(text []byte) bool {
	for len(text) > 0 {
		r, n := utf8.DecodeRune(text)
		if r >= 0xFDD0 && unicode.Is(unicode.Noncharacter_Code_Point, r) {
			return true
		}
		text = text[n:]
	}
	return false
}

// token applies the bounds for one token other than a string. A container
// opener is itself a value in its parent, so it is charged before its frame is
// pushed: charging only non-delimiter tokens would count an array of empty
// objects as one element however long it is.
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
	if rest := bytes.TrimLeft(b.data[b.dec.InputOffset():], jsonWhitespace); len(rest) > 0 {
		return &OffsetError{Err: ErrTrailingData, Offset: len(b.data) - len(rest)}
	}
	return nil
}

// element charges one array element. An object member is charged at its name
// instead, and a top-level value is an element of nothing.
func (b *bounder) element() error {
	f := b.open()
	if f == nil || f.object {
		return nil
	}
	f.index++
	return b.charge()
}

// name charges one object member, refuses the first repeat of a key under
// the object's plan, and an unknown member under RefuseUnknownFields, and
// resolves the member's destination type. start is the offset of the name's
// opening quote.
func (b *bounder) name(key string, start int) error {
	if err := b.charge(); err != nil {
		return err
	}
	f := b.open()
	f.expectName = false
	seen := key
	if f.plan.canon != nil {
		seen = f.plan.canon(key)
	}
	if _, dup := f.seen[seen]; dup {
		return &OffsetError{Err: ErrDuplicateKey, Offset: start, detail: fmt.Sprintf(": %q", keySnippet(key))}
	}
	if f.seen == nil {
		f.seen = make(map[string]struct{})
	}
	f.seen[seen] = struct{}{}
	if b.lim.RefuseUnknownFields && f.judged && f.plan.unknown(key, seen) {
		end := fmt.Sprintf(": the member name ending at byte %d", b.dec.InputOffset())
		return &OffsetError{Err: ErrUnknownField, Offset: start, detail: end}
	}
	f.next = f.plan.member(key, seen)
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

// maxReusedSeen is the widest name set a frame keeps for its next container.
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
	dst, judged := b.root, true
	if p := b.open(); p != nil {
		dst = p.next
		judged = p.judged && (!p.plan.array || p.index <= p.plan.arrayLen)
	}
	if b.depth == len(b.stack) {
		b.stack = append(b.stack, boundFrame{})
	}
	f := &b.stack[b.depth]
	f.plan = planFor(dst)
	f.next = f.plan.elem
	f.index = 0
	f.judged = judged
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
// name position is never charged as a value or compared as one.
func (b *bounder) valueDone() {
	if f := b.open(); f != nil && f.object {
		f.expectName = true
	}
}

// limit builds a bound rejection stamped with the offset reached so far.
func (b *bounder) limit(kind Kind, n int) error {
	return &LimitError{Kind: kind, Limit: n, Offset: int(b.dec.InputOffset())}
}

// readFault classifies a tokenizer refusal. Whether invalid UTF-8 or a lone
// surrogate escape caused it shows only in an unexported error value, so the
// reads are replayed with invalid text allowed: if the refused token then
// reads, its text was the only fault, and the replay locates its opening
// quote. The replay runs on refusal alone.
func (b *bounder) readFault() error {
	lenient := newTokenizer(b.data, true)
	quote := 0
	for range b.reads + 1 {
		var err error
		if lenient.PeekKind() == '"' {
			var raw jsontext.Value
			raw, err = lenient.ReadValue()
			quote = int(lenient.InputOffset()) - len(raw)
		} else {
			_, err = lenient.ReadToken()
		}
		if err != nil {
			return b.malformed()
		}
	}
	return invalidText(quote, int(b.dec.InputOffset()))
}

// invalidText builds an ErrInvalidUTF8 refusal for the string whose opening
// quote is at quote, its text naming after, a byte at or before it. It quotes
// none of the string.
func invalidText(quote, after int) error {
	return &OffsetError{Err: ErrInvalidUTF8, Offset: quote, detail: fmt.Sprintf(": in the string after byte %d", after)}
}

// malformed translates any other tokenizer error. Its offset is where the last
// complete token ends, at or before the fault: the fault's own position lives
// only in jsontext.SyntacticError, whose contents are documented as subject to
// change and whose text quotes document bytes on their way to a log line.
func (b *bounder) malformed() error {
	offset := int(b.dec.InputOffset())
	return &OffsetError{Err: ErrMalformed, Offset: offset, detail: fmt.Sprintf(": last complete token ends at byte %d", offset)}
}
