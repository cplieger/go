// Package next is the trial of jsonx's Unmarshal on encoding/json/v2.
package next

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
)

// ErrNoDestination reports that Unmarshal's destination was not a non-nil
// pointer.
var ErrNoDestination = errors.New("jsonx: destination must be a non-nil pointer")

// Limits are the bounds Unmarshal applies to one whole JSON value. Zero takes
// the default.
type Limits struct {
	MaxBytes, MaxElements, MaxDepth int
	// RefuseUnknownFields refuses an object member that names no field of the
	// struct it decodes into.
	RefuseUnknownFields bool
}

// rawNumber decodes a number into an any as the json.Number that was sent,
// since a float64 rounds an integer past 2^53.
var rawNumber = jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
	if dec.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	raw, err := dec.ReadValue()
	if err == nil {
		*v = json.Number(raw)
	}
	return err
})

// Unmarshal decodes one JSON value from data into v by the rules of
// encoding/json/v2, once the document is within lim. A failure leaves *v as it
// was and is an [*Error].
func Unmarshal(data []byte, v any, lim Limits) error {
	dst := reflect.ValueOf(v)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return ErrNoDestination
	}
	if err := bound(data, lim); err != nil {
		return err
	}
	fresh := reflect.New(dst.Type().Elem())
	err := jsonv2.Unmarshal(data, fresh.Interface(),
		jsonv2.WithUnmarshalers(rawNumber), jsonv2.RejectUnknownMembers(lim.RefuseUnknownFields))
	if err != nil {
		return newError(data, dst.Type().Elem(), err)
	}
	dst.Elem().Set(fresh.Elem())
	return nil
}

// bound counts data's elements and depth and builds nothing. It leaves a
// syntax fault to the decode, which stops at the same byte.
func bound(data []byte, lim Limits) error {
	if len(data) > lim.MaxBytes {
		return &Error{Kind: TooLong, Limit: lim.MaxBytes}
	}
	dec := lenient(data)
	for elements := 0; ; {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil
		}
		depth := dec.StackDepth()
		kind, n := dec.StackIndex(depth)
		switch k := tok.Kind(); {
		case k == '{' || k == '[':
			kind, n = dec.StackIndex(depth - 1)
			if depth > lim.MaxDepth {
				return &Error{Kind: TooDeep, Limit: lim.MaxDepth, Offset: dec.InputOffset()}
			}
		case k == '}' || k == ']':
			kind = 0
		}
		if kind == '[' || kind == '{' && n%2 == 1 {
			if elements++; elements > lim.MaxElements {
				return &Error{Kind: TooManyElements, Limit: lim.MaxElements, Offset: dec.InputOffset()}
			}
		}
		if dec.StackDepth() == 0 {
			rest := bytes.TrimLeft(data[dec.InputOffset():], " \t\r\n")
			if len(rest) > 0 {
				return &Error{Kind: TrailingData, Offset: int64(len(data) - len(rest))}
			}
			return nil
		}
	}
}

// lenient reads what [Unmarshal] refuses for its text or its names alone.
func lenient(data []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}
