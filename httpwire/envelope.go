package httpwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/cplieger/go/errcode"
)

// The envelope's bounds, shared by the writer and both decoders: string
// lengths are UTF-8 bytes.
const (
	maxEnvelopeString  = 4096
	maxReason          = 64
	maxFields          = 100
	maxUpstreamMessage = 512
	maxSafeInteger     = 1<<53 - 1 // the largest integer a JS number holds exactly
)

// MaxEnvelopeBytes is the most bytes an error body takes, the TypeScript
// MAX_ENVELOPE_BYTES: WriteError cuts an envelope's fields to fit it, and
// DecodeEnvelope refuses a longer body before parsing it.
const MaxEnvelopeBytes = 64 << 10

// Envelope is the decoded error body every listener of an app answers.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Envelope struct {
	Code        errcode.Code    `json:"code"`
	Message     string          `json:"message"`
	Remediation string          `json:"remediation"`
	Reason      string          `json:"reason,omitempty"`
	Fields      []EnvelopeField `json:"fields,omitempty"`
	// RetryAfterMS is the wait before a retry, in milliseconds; 0 is none.
	RetryAfterMS int64     `json:"retry_after_ms,omitempty"`
	Upstream     *Upstream `json:"upstream,omitempty"`
	// Detail is the code's typed detail, a JSON object, kept undecoded.
	Detail    json.RawMessage `json:"detail,omitempty"`
	RequestID string          `json:"request_id"`
}

// EnvelopeField is one entry of an error envelope's fields as it travels:
// a refused field's path, its field code, the sentence the writer wrote for
// that code, and the bound broken on a range code.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type EnvelopeField struct {
	Path    string         `json:"path"`
	Code    errcode.Code   `json:"code"`
	Message string         `json:"message"`
	Range   *EnvelopeRange `json:"range,omitempty"`
}

// EnvelopeRange is an envelope field's broken bound as it travels: a nil
// bound is none.
type EnvelopeRange struct {
	Min *int64            `json:"min,omitempty"`
	Max *int64            `json:"max,omitempty"`
	Of  errcode.RangeUnit `json:"of"`
}

// fixedFields is errcode's eight field codes, each with the one sentence the
// writer writes for it, in the TS half's SCHEMA_FIELD_CODES order.
var fixedFields = [...]struct {
	code    errcode.Code
	message string
}{
	{errcode.FieldMalformed, "The value is not in a form this field takes."},
	{errcode.FieldRequired, "The field is required."},
	{errcode.FieldUnknown, "The request takes no field at this path."},
	{errcode.FieldEnum, "The value is not one of the field's allowed values."},
	{errcode.FieldUnion, "The value names no case of the union, or a member of another case."},
	{errcode.FieldRange, "The value is outside the field's range."},
	{errcode.FieldPattern, "The value does not match the field's pattern."},
	{errcode.FieldDuplicate, "The list names this item twice."},
}

// FieldCodes answers errcode's eight field codes in the order the TS half's
// SCHEMA_FIELD_CODES lists them, each written with a fixed message.
func FieldCodes() []errcode.Code {
	out := make([]errcode.Code, len(fixedFields))
	for i, f := range fixedFields {
		out[i] = f.code
	}
	return out
}

// fixedMessage is the sentence written for one of FieldCodes.
func fixedMessage(code errcode.Code) (string, bool) {
	for _, f := range fixedFields {
		if f.code == code {
			return f.message, true
		}
	}
	return "", false
}

// DecodeEnvelope decodes an error body by the TypeScript decodeEnvelope's
// rules: at most MaxEnvelopeBytes of one JSON object of UTF-8 text, its
// four strings present, each member within the bounds above and written as
// its type (docs/wire.md, "The error envelope"), detail kept undecoded. A
// null member breaks its rule, an unknown one is ignored, a repeat refused.
func DecodeEnvelope(body []byte) (Envelope, error) {
	if len(body) > MaxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("httpwire: error envelope: %d bytes, over %d", len(body), MaxEnvelopeBytes)
	}
	if f := strictJSON(body, nil); f != nil {
		return Envelope{}, fmt.Errorf("httpwire: error envelope: a repeated member name or text that is not UTF-8 at %q", f.Path)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return Envelope{}, fmt.Errorf("httpwire: error envelope: %w", err)
	}
	if top == nil {
		return Envelope{}, errors.New("httpwire: error envelope: not an object")
	}
	var env Envelope
	var errs []error
	note := func(member string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("httpwire: error envelope %s: %w", member, err))
		}
	}
	code, err := codeMember(top, "code", maxEnvelopeString)
	env.Code = errcode.Code(code)
	note("code", err)
	env.Message, err = stringMember(top, "message", maxEnvelopeString)
	note("message", err)
	env.Remediation, err = stringMember(top, "remediation", maxEnvelopeString)
	note("remediation", err)
	env.RequestID, err = stringMember(top, "request_id", maxEnvelopeString)
	note("request_id", err)
	if _, ok := top["reason"]; ok {
		env.Reason, err = codeMember(top, "reason", maxReason)
		note("reason", err)
	}
	if raw, ok := top["fields"]; ok {
		env.Fields, err = decodeFields(raw)
		note("fields", err)
	}
	if raw, ok := top["retry_after_ms"]; ok {
		env.RetryAfterMS, err = decodeInteger(raw, 0, maxSafeInteger)
		note("retry_after_ms", err)
	}
	if raw, ok := top["upstream"]; ok {
		env.Upstream, err = decodeUpstream(raw)
		note("upstream", err)
	}
	if raw, ok := top["detail"]; ok {
		if _, problem := boundDetail(raw, true); problem != "" {
			note("detail", errors.New(problem))
		}
		env.Detail = raw
	}
	if len(errs) > 0 {
		return Envelope{}, errors.Join(errs...)
	}
	return env, nil
}

func decodeFields(raw json.RawMessage) ([]EnvelopeField, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, errors.New("not an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) > maxFields {
		return nil, fmt.Errorf("%d entries, over %d", len(items), maxFields)
	}
	out := make([]EnvelopeField, len(items))
	for i, item := range items {
		var err error
		if out[i], err = decodeField(item, i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// decodeField reads fields entry i.
func decodeField(item json.RawMessage, i int) (EnvelopeField, error) {
	obj, err := decodeObject(item)
	if err != nil {
		return EnvelopeField{}, fmt.Errorf("[%d]: %w", i, err)
	}
	var f EnvelopeField
	var code string
	var errs []error
	for _, m := range []struct {
		dst  *string
		name string
	}{{&f.Path, "path"}, {&code, "code"}, {&f.Message, "message"}} {
		if *m.dst, err = stringMember(obj, m.name, maxEnvelopeString); err != nil {
			errs = append(errs, fmt.Errorf("[%d].%s: %w", i, m.name, err))
		}
	}
	f.Code = errcode.Code(code)
	if raw, ok := obj["range"]; ok {
		if f.Range, err = decodeRange(raw, f.Code); err != nil {
			errs = append(errs, fmt.Errorf("[%d].range: %w", i, err))
		}
	}
	return f, errors.Join(errs...)
}

// decodeRange reads a field's range, which only a range code carries and
// errcode's Range.Valid must accept.
func decodeRange(raw json.RawMessage, code errcode.Code) (*EnvelopeRange, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	of, err := stringMember(obj, "of", maxEnvelopeString)
	if err != nil {
		return nil, fmt.Errorf("of: %w", err)
	}
	r := &EnvelopeRange{Of: errcode.RangeUnit(of)}
	for _, b := range []struct {
		dst  **int64
		name string
	}{{&r.Min, "min"}, {&r.Max, "max"}} {
		v, ok := obj[b.name]
		if !ok {
			continue
		}
		n, err := decodeInteger(v, -maxSafeInteger, maxSafeInteger)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.name, err)
		}
		*b.dst = &n
	}
	switch {
	case code != errcode.FieldRange:
		return nil, errors.New("a range on a code other than range")
	case !(errcode.Range{Min: r.Min, Max: r.Max, Of: r.Of}).Valid():
		return nil, errors.New("a unit outside errcode's four, a bound past ±(2^53 - 1), or min above max")
	}
	return r, nil
}

func decodeUpstream(raw json.RawMessage) (*Upstream, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	var u Upstream
	var errs []error
	if u.Service, err = codeMember(obj, "service", maxEnvelopeString); err != nil {
		errs = append(errs, fmt.Errorf("service: %w", err))
	}
	if u.Message, err = stringMember(obj, "message", maxUpstreamMessage); err != nil {
		errs = append(errs, fmt.Errorf("message: %w", err))
	}
	if s, ok := obj["status"]; ok {
		status, err := decodeInteger(s, 100, 599)
		if err != nil {
			errs = append(errs, fmt.Errorf("status: %w", err))
		}
		u.Status = int(status)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return &u, nil
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errors.New("not an object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// stringMember reads a required string member of at most limit bytes.
func stringMember(obj map[string]json.RawMessage, name string, limit int) (string, error) {
	raw, ok := obj[name]
	if !ok {
		return "", errors.New("missing")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", errors.New("not a string")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	if len(s) > limit {
		return "", fmt.Errorf("%d bytes, over %d", len(s), limit)
	}
	return s, nil
}

func codeMember(obj map[string]json.RawMessage, name string, limit int) (string, error) {
	s, err := stringMember(obj, name, limit)
	if err != nil {
		return "", err
	}
	if !isCode(s) {
		return "", fmt.Errorf("%q is not a code", s)
	}
	return s, nil
}

// decodeInteger requires a JSON number whose exact decimal value is a whole
// number from lo to hi, so 1.5e3 is the integer 1500 and
// 1.00000000000000001 is no integer.
func decodeInteger(raw json.RawMessage, lo, hi float64) (int64, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, errors.New("not a number")
	}
	r, ok := exactDecimal(string(raw))
	if !ok || !r.IsInt() || !r.Num().IsInt64() || r.Num().Int64() < int64(lo) || r.Num().Int64() > int64(hi) {
		return 0, fmt.Errorf("%s is not an integer from %.0f to %.0f", raw, lo, hi)
	}
	return r.Num().Int64(), nil
}

// isCode reports whether s is in the code grammar: one or more lowercase
// ASCII letters, digits and underscores.
func isCode(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
}

// maxExponent bounds a decimal's exponent, once its mantissa's zeros are
// cancelled, before big.Rat expands it.
const maxExponent = 10000

// exactDecimal is a JSON number token's exact value. Zero is zero at any
// exponent, and a mantissa's trailing zeros and fraction digits fold into
// its exponent first. Past maxExponent a value is beyond float64 (false),
// or, below it, nonzero and smaller than any bound a document states, so
// it stands as sign times 10^-(maxExponent+1).
func exactDecimal(text string) (*big.Rat, bool) {
	mant, exp := text, 0
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		e, err := strconv.Atoi(strings.TrimPrefix(text[i+1:], "+"))
		if err != nil {
			return nil, false
		}
		mant, exp = text[:i], e
	}
	neg := strings.HasPrefix(mant, "-")
	mant = strings.TrimPrefix(mant, "-")
	whole, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return new(big.Rat), true
	}
	exp -= len(frac)
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed)
	switch {
	case exp > maxExponent:
		return nil, false
	case exp < -maxExponent:
		trimmed, exp = "1", -(maxExponent + 1)
	}
	r, ok := new(big.Rat).SetString(trimmed + "e" + strconv.Itoa(exp))
	if ok && neg {
		r.Neg(r)
	}
	return r, ok
}
