package jsonx

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// ErrConfig is what a call that no document can satisfy fails with: a negative
// limit, or a destination that is not a non-nil pointer.
var ErrConfig = errors.New("jsonx: wrong call")

// Unmarshal decodes one JSON value from data into v by the rules of
// encoding/json/v2, once the document is within lim. A member's name counts as it
// is written, a name twice in one object is refused, and a number decoded into an
// any is a [json.Number]. On success *v is replaced, not merged into; on a
// failure it is as it was. A refused document is an [*Error].
func Unmarshal(data []byte, v any, lim Limits) error {
	dst := reflect.ValueOf(v)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return fmt.Errorf("%w: the destination must be a non-nil pointer", ErrConfig)
	}
	lim, err := lim.resolve()
	if err != nil {
		return err
	}
	if refused := within(data, lim); refused != nil {
		return refused
	}
	fresh := reflect.New(dst.Type().Elem())
	custom := rawNumbers
	if lim.RefuseNullItems {
		custom = rawNumbersNoNullItems
	}
	err = jsonv2.Unmarshal(data, fresh.Interface(),
		jsonv2.WithUnmarshalers(custom), jsonv2.RejectUnknownMembers(lim.RefuseUnknownFields))
	if err != nil {
		return newError(data, dst.Type().Elem(), err)
	}
	dst.Elem().Set(fresh.Elem())
	return nil
}

// within counts data's elements and depth and builds nothing. It returns nil at
// a syntax fault, since the decode stops at the same byte and names it.
func within(data []byte, lim Limits) error {
	if len(data) > lim.MaxBytes {
		return &Error{Kind: TooLong, Limit: lim.MaxBytes, Offset: int64(lim.MaxBytes)}
	}
	dec := lenient(data)
	for elements := 0; ; {
		before := dec.InputOffset()
		tok, err := dec.ReadToken()
		if err != nil {
			return nil //nolint:nilerr // the decode reports it
		}
		depth := dec.StackDepth()
		if depth > lim.MaxDepth {
			return &Error{Kind: TooDeep, Limit: lim.MaxDepth, Offset: tokenAt(data, before)}
		}
		if counts(dec, tok.Kind()) {
			elements++
		}
		if elements > lim.MaxElements {
			return &Error{Kind: TooManyElements, Limit: lim.MaxElements, Offset: tokenAt(data, before)}
		}
		if depth == 0 {
			return ends(data, dec.InputOffset())
		}
	}
}

// tokenAt is where the token after offset begins.
func tokenAt(data []byte, offset int64) int64 {
	return int64(len(data) - len(bytes.TrimLeft(data[offset:], jsonWhitespace+",:")))
}

// ends refuses anything but whitespace from offset on, where the value ended.
func ends(data []byte, offset int64) error {
	rest := bytes.TrimLeft(data[offset:], jsonWhitespace)
	if len(rest) == 0 {
		return nil
	}
	return &Error{Kind: TrailingData, Offset: int64(len(data) - len(rest))}
}

// counts reports whether the token of kind k that dec has just read begins an
// array's element or is a member's name.
func counts(dec *jsontext.Decoder, k jsontext.Kind) bool {
	depth := dec.StackDepth()
	switch k {
	case '}', ']':
		return false
	case '{', '[':
		depth-- // the container that holds the one just opened
	}
	in, n := dec.StackIndex(depth)
	return in == '[' || in == '{' && n%2 == 1
}

// lenient reads what [Unmarshal] refuses for its text or its names alone.
func lenient(data []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

// rawNumbers decodes a number into an any as it was sent, since a float64 rounds
// an integer past 2^53.
var rawNumbers = jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
	if dec.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	raw, err := dec.ReadValue()
	if err == nil {
		*v = json.Number(raw)
	}
	return err
})

var errNullItem = errors.New("jsonx: null in an array whose elements cannot be null")

var rawNumbersNoNullItems = jsonv2.JoinUnmarshalers(rawNumbers, jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v any) error {
	if dec.PeekKind() != 'n' {
		return errors.ErrUnsupported
	}
	if in, _ := dec.StackIndex(dec.StackDepth()); in != '[' {
		return errors.ErrUnsupported
	}
	switch t := reflect.TypeOf(v).Elem(); t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return errors.ErrUnsupported
	default:
		// A text method is not asked about a null, and Go makes a zero of it for
		// these two before their own method is.
		if hasAny(t, jsonMethods) && t != reflect.TypeFor[time.Time]() && t != reflect.TypeFor[json.Number]() {
			return errors.ErrUnsupported
		}
	}
	return errNullItem
}))
