package jsonx

import "fmt"

// Limits are the bounds [Unmarshal] applies to one whole JSON value, written
// keyed, as in Limits{MaxElements: 10_000}. A zero field takes its
// [DefaultLimits] value, so a caller sets only what its document contract
// tightens, and a bound added in a later release takes its default in every
// keyed literal and in Limits{}, where a positional literal stops compiling. A
// negative field fails with [ErrConfig], and no field is ever read as unbounded.
// Size them from the document CONTRACT, not from the transport cap: the gap
// between the two is the amplification headroom these bounds remove.
type Limits struct {
	// MaxBytes caps len(data), checked before anything is parsed. It is the
	// bound for one long SCALAR, which counting elements cannot see: a
	// top-level string costs no element at all, and the same string inside an
	// array costs one whatever its length. It is also the least amplifying
	// axis, because a long string allocates about its own length. A caller
	// with its own transport cap sets this to that cap, so the two agree.
	MaxBytes int
	// MaxElements caps every array element and object member at every depth,
	// subtrees the destination type ignores included. It is the bound that
	// carries the guarantee, because compact elements make a small body
	// expensive: {} is two bytes on the wire and a whole value once decoded,
	// so a body of empty objects under MaxBytes allocates many times its own
	// size through json.Unmarshal, where [Unmarshal] refuses it at element
	// MaxElements+1.
	MaxElements int
	// MaxDepth caps container nesting: the peak number of simultaneously open
	// objects and arrays. Above 10,000 the ceiling of encoding/json/jsontext
	// fires first, as a [Malformed] document.
	MaxDepth int
	// RefuseUnknownFields refuses, as [UnknownField], an object member that names
	// no field of the struct it decodes into, at any depth. A map or an any has no
	// unknown members, and a type that decodes itself is not looked into. Set it
	// in a server decoding request bodies, where a misspelt member would otherwise
	// be dropped silently.
	RefuseUnknownFields bool
	// RefuseNullItems refuses, as [NullItem], a null in an array whose Go elements
	// cannot be null, such as an int, where the decoder would make a 0 of it. A
	// null member of an object is left alone, and so is an element that decodes
	// its own JSON.
	RefuseNullItems bool
}

// DefaultLimits returns bounds sized for a structured JSON API response, where
// fields are short and nesting is shallow. They are a starting point, not a
// recommendation: a caller that knows its document contract tightens them, and
// one decoding genuinely large documents raises them deliberately rather than
// discovering the rejection in production.
func DefaultLimits() Limits {
	return Limits{
		MaxBytes:    8 << 20,
		MaxElements: 100_000,
		MaxDepth:    64,
	}
}

// resolve returns l with every zero bound replaced by its DefaultLimits value,
// or the first negative bound as an ErrConfig. It assigns field by field,
// with no pointer into l, so l stays on the stack and the accepting path
// allocates nothing for it.
func (l Limits) resolve() (Limits, error) {
	def := DefaultLimits()
	var err error
	if l.MaxBytes, err = orDefault("Limits.MaxBytes", l.MaxBytes, def.MaxBytes); err != nil {
		return Limits{}, err
	}
	if l.MaxElements, err = orDefault("Limits.MaxElements", l.MaxElements, def.MaxElements); err != nil {
		return Limits{}, err
	}
	if l.MaxDepth, err = orDefault("Limits.MaxDepth", l.MaxDepth, def.MaxDepth); err != nil {
		return Limits{}, err
	}
	return l, nil
}

// orDefault returns n, def when n is zero, or an ErrConfig when n is negative.
func orDefault(field string, n, def int) (int, error) {
	switch {
	case n < 0:
		return 0, fmt.Errorf("%w: %s must not be negative, got %d", ErrConfig, field, n)
	case n == 0:
		return def, nil
	}
	return n, nil
}
