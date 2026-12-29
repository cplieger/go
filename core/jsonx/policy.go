package jsonx

import "math"

// Disposition is what a Policy does when a parse fact holds. The zero
// value is Reject, so an unset Policy field fails closed.
type Disposition uint8

const (
	// Reject returns a *ParseError for the fact.
	Reject Disposition = iota
	// Zero tolerates the fact: the value decodes to 0 with no error,
	// treating the oddity as an absent value.
	Zero
	// Accept uses the parsed value despite the fact. It is meaningful
	// only for the facts that still carry a usable integer -
	// Policy.PaddedString and Policy.FloatForm. On every other field a
	// value does not exist (null, garbage) or would have to be corrupted
	// to produce one (fractional, out of range), so Accept there is
	// treated as Reject: misuse fails loudly instead of inventing data.
	Accept
)

// Policy decides, fact by fact, how ParseInt treats one number-or-string
// JSON value; copy a ready-made one and adjust fields for a variant. The zero
// Policy rejects every fact and accepts only 0, and MinValue and MaxValue are
// never defaulted. A number passes PaddedString, FloatForm, Fractional, then
// the range check; any other shape goes by its Shape first. A field added
// later gives, at its zero value, the outcome every earlier policy gives that
// input. docs/how-it-works.md has the gate order and how Policy grows.
type Policy struct {
	// MinValue is the smallest accepted value; anything below is
	// OutOfRange.
	MinValue int64
	// MaxValue is the largest accepted value; anything above (including
	// any int64 overflow) is OutOfRange.
	MaxValue int64
	// Null handles the JSON null literal (Zero or Reject).
	Null Disposition
	// EmptyInput handles zero-length input (Zero or Reject). Real
	// decoders never produce it; it exists for direct callers emulating
	// the "absent field" case.
	EmptyInput Disposition
	// EmptyString handles exactly `""` (Zero or Reject).
	EmptyString Disposition
	// MalformedString handles tokens that start with '"' but are not
	// valid JSON strings (Zero or Reject).
	MalformedString Disposition
	// NonNumericString handles valid strings whose content is not a
	// decimal number, e.g. "unknown" (Zero or Reject).
	NonNumericString Disposition
	// OtherShape handles objects, arrays, booleans, and invalid tokens
	// (Zero or Reject).
	OtherShape Disposition
	// PaddedString handles numeric string content with surrounding ASCII
	// whitespace, e.g. " 12 " (Accept, Zero, or Reject).
	PaddedString Disposition
	// FloatForm handles float-syntax literals, e.g. "9.0" or 1e3
	// (Accept, Zero, or Reject). When accepted, the Fractional and range
	// gates still apply to the value.
	FloatForm Disposition
	// Fractional handles non-integral values, e.g. 1.5 (Zero or Reject).
	// There is no Accept: this package never truncates.
	Fractional Disposition
	// OutOfRange handles values outside [MinValue, MaxValue], including
	// int64 overflows (Zero or Reject).
	OutOfRange Disposition
}

// TolerantZero returns the policy for an upstream id field where one bad
// value must not fail the record: any odd shape or invalid value decodes to
// 0, except a malformed JSON string, which is an error. Integral float forms
// and padded numeric strings are accepted, a fractional value zeroes rather
// than truncates, and the range is [0, math.MaxInt32]; copy the policy and
// raise MaxValue to widen it. README "The three policies" gives the reasons.
func TolerantZero() Policy {
	return Policy{
		MinValue:         0,
		MaxValue:         math.MaxInt32,
		Null:             Zero,
		EmptyInput:       Zero,
		EmptyString:      Zero,
		MalformedString:  Reject,
		NonNumericString: Zero,
		OtherShape:       Zero,
		PaddedString:     Accept,
		FloatForm:        Accept,
		Fractional:       Zero,
		OutOfRange:       Zero,
	}
}

// Strict returns the strict policy. It accepts a bare integer or a quoted
// decimal integer anywhere in int64, tolerates null and "" as 0 (an absent value
// in either representation), and rejects everything else - float forms
// (even integral ones), padded strings, non-numeric strings, non-number
// shapes, overflows, and zero-length input.
func Strict() Policy {
	return Policy{
		MinValue:         math.MinInt64,
		MaxValue:         math.MaxInt64,
		Null:             Zero,
		EmptyInput:       Reject,
		EmptyString:      Zero,
		MalformedString:  Reject,
		NonNumericString: Reject,
		OtherShape:       Reject,
		PaddedString:     Reject,
		FloatForm:        Reject,
		Fractional:       Reject,
		OutOfRange:       Reject,
	}
}

// StrictAbsentZero returns the strict policy with zero-length input
// tolerated as 0, for a caller that passes empty bytes for a field the JSON
// left out. It is identical to Strict in every other field - a drift-guard
// test enforces that.
func StrictAbsentZero() Policy {
	p := Strict()
	p.EmptyInput = Zero
	return p
}

// Integer is any whole-number type.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// ParseInt classifies one JSON value's raw bytes and applies the policy: the
// parsed value on acceptance, 0 on a tolerated fact, or a *ParseError naming the
// rejecting gate. A value that T cannot hold is out of range, and so is any above
// [math.MaxInt64], whatever T is. The ready-made field types (TolerantZeroInt,
// StrictInt, StrictAbsentZeroInt) wrap it for struct-tag use.
func ParseInt[T Integer](data []byte, p Policy) (T, error) {
	facts := Classify(data)
	d, r := p.gate(facts)
	switch v := T(facts.Value); {
	case d != Accept:
		return 0, refuse(d, r, facts)
	case int64(v) != facts.Value || (v < 0) != (facts.Value < 0):
		return 0, refuse(p.OutOfRange, ReasonOutOfRange, facts)
	default:
		return v, nil
	}
}

// gate is what the policy says to a value's facts, Accept where every gate lets
// it pass, and the gate that did not.
func (p Policy) gate(facts Facts) (Disposition, Reason) {
	switch {
	case facts.Shape != ShapeNumber && facts.Shape != ShapeNumericString:
		d, r := p.shapeGate(facts.Shape)
		return noValue(d), r
	case facts.Padded && p.PaddedString != Accept:
		return p.PaddedString, ReasonPaddedString
	case facts.FloatForm && p.FloatForm != Accept:
		return p.FloatForm, ReasonFloatForm
	case facts.Fractional:
		return noValue(p.Fractional), ReasonFractional
	case facts.Overflow || facts.Value < p.MinValue || facts.Value > p.MaxValue:
		return noValue(p.OutOfRange), ReasonOutOfRange
	}
	return Accept, ""
}

// shapeGate maps a non-numeric shape to its policy disposition and
// rejection reason.
func (p Policy) shapeGate(s Shape) (Disposition, Reason) {
	switch s {
	case ShapeEmpty:
		return p.EmptyInput, ReasonEmptyInput
	case ShapeNull:
		return p.Null, ReasonNull
	case ShapeEmptyString:
		return p.EmptyString, ReasonEmptyString
	case ShapeMalformedString:
		return p.MalformedString, ReasonMalformedString
	case ShapeNonNumericString:
		return p.NonNumericString, ReasonNonNumericString
	default: // ShapeOther (the numeric shapes never reach here)
		return p.OtherShape, ReasonOtherShape
	}
}

// noValue is d for a fact that leaves nothing to accept, where Accept is a
// mistake and refuses ([Disposition]).
func noValue(d Disposition) Disposition {
	if d == Zero {
		return Zero
	}
	return Reject
}

// refuse is nil where the policy tolerates the fact as 0.
func refuse(d Disposition, r Reason, facts Facts) error {
	if d == Zero {
		return nil
	}
	return &ParseError{Reason: r, Facts: facts}
}
