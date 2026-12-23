package fixtures

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Answer is one recorded HTTP answer and where it came from. A test may
// also build one in code for a replay.
type Answer struct {
	Header  http.Header // the response headers as recorded, names in the case they arrived
	Source  string      // what answered: the upstream, its version, the recording it was cut from
	Read    string      // the date the answer was read, in time.DateOnly form
	Request string      // what was asked and with which kind of credential, never the credential
	Body    []byte      // the response body, any bytes
	Status  int         // the response status, 200 to 599
}

// file is an answer's file form.
type file struct { //nolint:govet // fieldalignment: the member order is the order Encode writes
	Source  string          `json:"source"`
	Read    string          `json:"read"`
	Request string          `json:"request"`
	Status  int             `json:"status"`
	Headers http.Header     `json:"headers,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
}

const contentType = "Content-Type"

var members = []string{"source", "read", "request", "status", "headers", "body"}

var errBody = errors.New("body is neither a string nor a base64 object")

// Decode returns the answer a file holds. Its error never quotes the file.
// It names the member, the header by its number or a byte offset counting
// from 0, where one applies. A syntax error names the byte where the token
// it could not read starts, or says the file ends early when no byte is left.
func Decode(b []byte) (Answer, error) {
	if err := strict(b); err != nil {
		return Answer{}, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return Answer{}, typeError(err)
	}
	body, err := decodeBody(f.Body)
	if err != nil {
		return Answer{}, err
	}
	a := Answer{Source: f.Source, Read: f.Read, Request: f.Request, Status: f.Status, Body: body}
	if len(f.Headers) > 0 {
		a.Header = f.Headers
	}
	if err := validate(&a); err != nil {
		return Answer{}, err
	}
	return a, nil
}

// Encode returns a's file form, which Decode reads back as a. It refuses an
// answer Decode would refuse and one the file cannot hold: a source,
// request or header value that is not UTF-8.
func Encode(a Answer) ([]byte, error) { //nolint:gocritic // hugeParam: a test builds an Answer inline, and a value leaves the caller's unchanged
	if err := validate(&a); err != nil {
		return nil, err
	}
	f := file{Source: a.Source, Read: a.Read, Request: a.Request, Status: a.Status, Headers: a.Header}
	if len(a.Body) > 0 {
		var v any = map[string]string{"base64": base64.StdEncoding.EncodeToString(a.Body)}
		if utf8.Valid(a.Body) {
			v = string(a.Body)
		}
		raw, err := marshal(v, "")
		if err != nil {
			return nil, err
		}
		f.Body = raw
	}
	return marshal(f, "  ")
}

// marshal leaves <, > and & as they are, so an HTML or XML body stays
// readable in its file.
func marshal(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// strict refuses what encoding/json accepts but an answer file must not
// hold. A repeated member matters most: Unmarshal keeps its last value, so
// the check would never read the first one, which is still committed.
func strict(b []byte) error {
	if !utf8.Valid(b) {
		return fmt.Errorf("not UTF-8 at byte %d", invalidUTF8(b))
	}
	r := reader{dec: json.NewDecoder(bytes.NewReader(b)), b: b}
	r.dec.UseNumber()
	tok, _, err := r.token(0)
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("not a JSON object")
	}
	if err := r.object(true); err != nil {
		return err
	}
	if off := r.at(0); off < int64(len(b)) {
		return fmt.Errorf("text after the object at byte %d", off)
	}
	return nil
}

// reader reads a file's tokens and places a syntax error itself:
// encoding/json documents the offset of the tokens it returns
// (InputOffset), not where a token it refuses went wrong. So the error
// names the byte where the next token starts, past white space and the one
// comma or colon the grammar expects there, and the token reader decides
// only whether that token is JSON.
type reader struct {
	dec *json.Decoder
	b   []byte
}

// at returns where the next token starts: tokenAt from the end of the last
// token read.
func (r *reader) at(sep byte) int64 { return tokenAt(r.b, r.dec.InputOffset(), sep) }

// tokenAt returns the offset of the first byte at or after off in b that is
// not JSON white space, past one sep when sep is that byte (0 skips none).
func tokenAt(b []byte, off int64, sep byte) int64 {
	off = space(b, off)
	if sep != 0 && off < int64(len(b)) && b[off] == sep {
		off = space(b, off+1)
	}
	return off
}

func space(b []byte, off int64) int64 {
	for off < int64(len(b)) && strings.IndexByte(" \t\r\n", b[off]) >= 0 {
		off++
	}
	return off
}

// token reads the token that starts at r.at(sep) and returns that offset.
func (r *reader) token(sep byte) (json.Token, int64, error) {
	at := r.at(sep)
	tok, err := r.dec.Token()
	switch {
	case err == nil:
		return tok, at, nil
	case at == int64(len(r.b)):
		return nil, at, errors.New("not JSON: the file ends early")
	}
	return nil, at, fmt.Errorf("not JSON at byte %d", at)
}

// closes reports whether the next byte is end, which may close an object or
// array before its first item or right after an item, never after a comma.
func (r *reader) closes(end byte) bool {
	off := r.at(0)
	return off < int64(len(r.b)) && r.b[off] == end
}

// object reads an object's members after its '{' and its '}', refusing a
// member that repeats; top also refuses one outside the answer's members.
func (r *reader) object(top bool) error {
	seen := map[string]bool{}
	for sep := byte(0); !r.closes('}'); sep = ',' {
		tok, at, err := r.token(sep)
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		switch {
		case top && !slices.Contains(members, key):
			return fmt.Errorf("an unknown member at byte %d", at)
		case seen[key]:
			return fmt.Errorf("a member repeats at byte %d", at)
		}
		seen[key] = true
		if err := r.value(':'); err != nil {
			return err
		}
	}
	_, _, err := r.token(0)
	return err
}

func (r *reader) value(sep byte) error {
	tok, _, err := r.token(sep)
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		return r.object(false)
	case json.Delim('['):
		return r.array()
	}
	return nil
}

func (r *reader) array() error {
	for sep := byte(0); !r.closes(']'); sep = ',' {
		if err := r.value(sep); err != nil {
			return err
		}
	}
	_, _, err := r.token(0)
	return err
}

func invalidUTF8(b []byte) int {
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 {
			return i
		}
		i += n
	}
	return len(b)
}

// typeError names the answer member holding the wrong type and drops
// encoding/json's text, which quotes the member's name. It gives no offset:
// encoding/json's points at a value's end or inside it, by its kind.
func typeError(err error) error {
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		if field, _, _ := strings.Cut(te.Field, "."); slices.Contains(members, field) {
			return fmt.Errorf("%s has the wrong type", field)
		}
		return errors.New("a member has the wrong type")
	}
	return errors.New("not an answer")
}

func decodeBody(raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if bytes.Equal(raw, []byte("null")) {
		return nil, errBody
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil, nil
		}
		return []byte(s), nil
	}
	var o map[string]string
	if json.Unmarshal(raw, &o) != nil || len(o) != 1 || o["base64"] == "" {
		return nil, errBody
	}
	b, err := base64.StdEncoding.Strict().DecodeString(o["base64"])
	if err != nil {
		return nil, errors.New("body is not strict standard base64")
	}
	return b, nil
}

// validate holds an answer to the file format.
func validate(a *Answer) error {
	switch {
	case a.Source == "":
		return errors.New("source is required")
	case a.Read == "":
		return errors.New("read is required")
	case !isDate(a.Read):
		return errors.New("read is not a date in 2006-01-02 form")
	case a.Request == "":
		return errors.New("request is required")
	case !utf8.ValidString(a.Source):
		return errors.New("source is not UTF-8")
	case !utf8.ValidString(a.Request):
		return errors.New("request is not UTF-8")
	}
	return servable(a)
}

func isDate(s string) bool {
	d, err := time.Parse(time.DateOnly, s)
	return err == nil && d.Format(time.DateOnly) == s
}

// servable holds the parts of an answer a replay writes: a status a final
// answer can carry, headers it can write as recorded, and no body where HTTP
// sends none (RFC 9110 15.3.5, 15.4.5).
func servable(a *Answer) error {
	if a.Status < 200 || a.Status > 599 {
		return errors.New("status is outside 200 to 599")
	}
	if len(a.Body) > 0 && (a.Status == http.StatusNoContent || a.Status == http.StatusNotModified) {
		return errors.New("body is not allowed with status 204 or 304")
	}
	names := headerNames(a.Header)
	for i := range names {
		if err := servableHeader(a, names, i); err != nil {
			return err
		}
	}
	return nil
}

// servableHeader holds a's header names[i]; its error numbers it from 1.
// net/http drops Content-Type from a 304 by its canonical key
// (suppressedHeaders304), so a 304 may carry none in any case.
func servableHeader(a *Answer, names []string, i int) error {
	name, values, n := names[i], a.Header[names[i]], i+1
	switch {
	case !isToken(name):
		return fmt.Errorf("header %d has a name that is not a token", n)
	case isFraming(name):
		return fmt.Errorf("header %d is a framing header the server writes", n)
	case len(values) == 0:
		return fmt.Errorf("header %d has no value", n)
	case slices.ContainsFunc(values, hasControl):
		return fmt.Errorf("header %d has a value holding a control character", n)
	case slices.ContainsFunc(values, func(v string) bool { return !utf8.ValidString(v) }):
		return fmt.Errorf("header %d has a value that is not UTF-8", n)
	case a.Status == http.StatusNotModified && http.CanonicalHeaderKey(name) == contentType:
		return fmt.Errorf("header %d is Content-Type, which status 304 does not send", n)
	case i > 0 && http.CanonicalHeaderKey(names[i-1]) == http.CanonicalHeaderKey(name):
		return fmt.Errorf("header %d repeats header %d in another case", n, i)
	}
	return nil
}

// headerNames returns h's names sorted canonically, so "header N" names
// the same header in Decode's errors and in a check's findings.
func headerNames(h http.Header) []string {
	return slices.SortedFunc(maps.Keys(h), func(a, b string) int {
		return cmp.Or(cmp.Compare(http.CanonicalHeaderKey(a), http.CanonicalHeaderKey(b)), cmp.Compare(a, b))
	})
}

// isToken reports whether s is an RFC 9110 5.6.2 token.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !isTchar(s[i]) {
			return false
		}
	}
	return true
}

func isTchar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// isFraming reports a header the server derives from the bytes it writes
// (RFC 9112 6); a recorded one would contradict the replayed body.
func isFraming(name string) bool {
	c := http.CanonicalHeaderKey(name)
	return c == "Content-Length" || c == "Transfer-Encoding"
}

// hasControl reports a byte RFC 9110 5.5 bars from a field value: a control
// character other than HTAB, or DEL.
func hasControl(v string) bool {
	return strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f })
}
