package httpwire

import (
	"fmt"
	"slices"
)

// The field codes the binder answers in a FieldError, the TS half's
// SCHEMA_FIELD_CODES in the same order. An app's own codes,
// from a Refusal method, sit beside them.
const (
	FieldCodeMalformed = "malformed"
	FieldCodeRequired  = "required"
	FieldCodeUnknown   = "unknown"
	FieldCodeEnum      = "enum"
	FieldCodeUnion     = "union"
	FieldCodeRange     = "range"
	FieldCodePattern   = "pattern"
)

// RangeUnit is what a FieldRange's bounds count.
type RangeUnit string

// The units a FieldRange counts in.
const (
	RangeValue      RangeUnit = "value"
	RangeCharacters RangeUnit = "characters"
	RangeBytes      RangeUnit = "bytes"
	RangeItems      RangeUnit = "items"
)

// Values lists every unit, in the order a document lists them.
func (RangeUnit) Values() []string {
	return []string{string(RangeValue), string(RangeCharacters), string(RangeBytes), string(RangeItems)}
}

// FieldRange is the bounds a FieldCodeRange refusal broke; a nil bound is
// none. The writer leaves out a range on any other code, one with Min above
// Max, a bound past ±(2^53 - 1) or an unknown unit.
type FieldRange struct {
	Min *int64    `json:"min,omitempty"`
	Max *int64    `json:"max,omitempty"`
	Of  RangeUnit `json:"of"`
}

// OutOfRange is a FieldCodeRange refusal at path of a value outside lo to
// hi, counted in of.
func OutOfRange(path string, lo, hi int64, of RangeUnit) FieldError {
	message := fmt.Sprintf("%d to %d %s", lo, hi, of)
	if of == RangeValue {
		message = fmt.Sprintf("an integer from %d to %d", lo, hi)
	}
	return FieldError{Path: path, Code: FieldCodeRange, Message: message, Range: &FieldRange{Min: &lo, Max: &hi, Of: of}}
}

func rangeError(message string, r *FieldRange) *FieldError {
	return &FieldError{Code: FieldCodeRange, Message: message, Range: r}
}

// span is lo to hi as a range, a bound past a safe integer left out, since
// a JS reader cannot hold it exactly; nil when both are.
func span(lo, hi int64, of RangeUnit) *FieldRange {
	r := &FieldRange{Of: of}
	if lo >= -maxSafeInteger && lo <= maxSafeInteger {
		r.Min = &lo
	}
	if hi >= -maxSafeInteger && hi <= maxSafeInteger {
		r.Max = &hi
	}
	if r.Min == nil && r.Max == nil {
		return nil
	}
	return r
}

// rangeProblem says why r cannot ride a field error of code, or "".
func rangeProblem(code string, r *FieldRange) string {
	safe := func(b *int64) bool { return b == nil || *b >= -maxSafeInteger && *b <= maxSafeInteger }
	switch {
	case code != FieldCodeRange:
		return "a range on a code other than " + FieldCodeRange
	case !slices.Contains(r.Of.Values(), string(r.Of)):
		return fmt.Sprintf("a unit outside %q", r.Of.Values())
	case !safe(r.Min) || !safe(r.Max):
		return "a bound past ±(2^53 - 1)"
	case r.Min != nil && r.Max != nil && *r.Min > *r.Max:
		return "min above max"
	}
	return ""
}
