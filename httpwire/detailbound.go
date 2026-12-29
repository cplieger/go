package httpwire

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/cplieger/go/core/textsafe"
)

// The typed detail's bounds, shared by the writer and both decoders.
const (
	// maxDetail bounds the detail's RFC 8785 encoding, whose length is
	// JSON.stringify's for the value the TS reader decodes.
	maxDetail       = maxEnvelopeString
	maxDetailDepth  = 8   // the detail object itself is depth 1
	maxDetailString = 512 // UTF-8 bytes of one string, a member name included
)

// boundDetail answers raw, one JSON object, re-encoded with every string,
// member names included, cleaned to one line of at most maxDetailString
// bytes; or the bound it breaks: 100 members per object, 100 items per
// array, depth 8, and maxDetail bytes. With strict, a string the cleaning
// would change breaks it too, so a reader refuses what a writer cleans.
func boundDetail(raw []byte, strict bool) (out []byte, problem string) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf)
	for started, done := false, false; ; started = true {
		tok, err := dec.ReadToken()
		switch {
		case errors.Is(err, io.EOF) && done:
			return detailSize(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
		case err != nil:
			return nil, fmt.Sprintf("the detail is not JSON (%T)", err)
		case done || !started && tok.Kind() != '{':
			return nil, "the detail is not one JSON object"
		}
		if tok, problem = detailToken(dec, tok, strict); problem != "" {
			return nil, problem
		}
		if err := enc.WriteToken(tok); err != nil {
			return nil, fmt.Sprintf("the cleaned detail does not encode, as when two member names clean to one (%T)", err)
		}
		done = dec.StackDepth() == 0
	}
}

// detailToken answers tok, just read from dec, cleaned, or the bound its
// place in the detail breaks.
func detailToken(dec *jsontext.Decoder, tok jsontext.Token, strict bool) (out jsontext.Token, problem string) {
	depth := dec.StackDepth()
	kind, n := dec.StackIndex(depth)
	switch {
	case depth > maxDetailDepth:
		return tok, fmt.Sprintf("the detail nests deeper than %d", maxDetailDepth)
	case kind == '{' && n > 2*maxFields, kind == '[' && n > maxFields:
		return tok, fmt.Sprintf("an object or array of the detail holds over %d entries", maxFields)
	case tok.Kind() == '0':
		if _, err := strconv.ParseFloat(tok.String(), 64); err != nil {
			return tok, "a detail number is past what a float64 holds, which a JavaScript reader reads as Infinity"
		}
		return tok, ""
	case tok.Kind() != '"':
		return tok, ""
	}
	s := tok.String()
	clean, _ := textsafe.SanitizeSingleLineCapped(s, maxDetailString, "…")
	if strict && clean != s {
		return tok, fmt.Sprintf("a detail string is not one line of at most %d bytes", maxDetailString)
	}
	return jsontext.String(clean), ""
}

// detailSize answers out, or why its RFC 8785 encoding is over maxDetail.
func detailSize(out []byte) (detail []byte, problem string) {
	v := jsontext.Value(bytes.Clone(out))
	if err := v.Canonicalize(); err != nil {
		return nil, fmt.Sprintf("the detail does not canonicalize (%T)", err)
	}
	if len(v) > maxDetail {
		return nil, fmt.Sprintf("the detail is %d bytes encoded, over %d", len(v), maxDetail)
	}
	return out, ""
}
