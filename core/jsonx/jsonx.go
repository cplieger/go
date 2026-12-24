// Package jsonx is the little that Go's own encoding/json/v2 leaves out for
// JSON from another program. That package already refuses a name that stands
// twice, broken UTF-8 and anything after the document, and unknown names if
// asked; use it directly where these two things are not needed:
//
//   - [Unmarshal] refuses a document of too many small parts, which would
//     take many times its size in memory.
//   - [Int] and [LooseInt] are fields for services that send a number now as
//     12, now as "12", now not at all.
package jsonx

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// MaxSafeInteger is the largest whole number a page's code can hold exactly.
const MaxSafeInteger = 1<<53 - 1

// ErrTooMany is a document with more values than allowed.
var ErrTooMany = errors.New("jsonx: the document has too many values")

// Unmarshal reads one document into v as json.Unmarshal of encoding/json/v2
// does. One with more than most values and names, however deep, is refused before
// anything is built. Limit the bytes where they are read. Names count without
// regard to case unless opts say otherwise, since that is what services were
// written against.
func Unmarshal(data []byte, v any, most int, opts ...json.Options) error {
	d := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for n := 0; ; {
		t, err := d.ReadToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if k := t.Kind(); k != '}' && k != ']' {
			n++
		}
		if n > most {
			return ErrTooMany
		}
	}
	return json.Unmarshal(data, v, append([]json.Options{json.MatchCaseInsensitiveNames(true)}, opts...)...)
}

// Int is a whole number that may come as 12, 12.0, "12", "" or null; the last
// two are 0. Anything else is an error.
type Int int64

// LooseInt is an Int for which everything that is no whole number is 0, for a
// field that is not worth losing the document.
type LooseInt int64

// UnmarshalJSON reads i.
func (i *Int) UnmarshalJSON(b []byte) error {
	n, err := number(b)
	*i = Int(n)
	return err
}

// UnmarshalJSON reads i. It never fails.
func (i *LooseInt) UnmarshalJSON(b []byte) error {
	n, _ := number(b)
	*i = LooseInt(n)
	return nil
}

func number(b []byte) (int64, error) {
	text := string(b)
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(b, &text); err != nil {
			return 0, err
		}
		if text == "" {
			return 0, nil
		}
	} else if text == "null" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil && f == math.Trunc(f) && math.Abs(f) <= MaxSafeInteger {
		return int64(f), nil
	}
	return 0, fmt.Errorf("%.40q is not a whole number", text)
}
