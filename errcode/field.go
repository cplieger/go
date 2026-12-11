package errcode

import (
	"strconv"
	"unicode/utf8"
)

// The field codes every holder shares. A field may also carry a code of its
// own error row, such as one naming a domain refusal that concerns that field.
const (
	FieldMalformed Code = "malformed"
	FieldRequired  Code = "required"
	FieldUnknown   Code = "unknown"
	FieldEnum      Code = "enum"
	FieldUnion     Code = "union"
	FieldRange     Code = "range"
	FieldPattern   Code = "pattern"
	FieldDuplicate Code = "duplicate"
)

// RangeUnit is what a Range's bounds count.
type RangeUnit string

// Values returns the four units in declaration order, the members a wire
// document lists for a RangeUnit. Each call returns a fresh slice.
func (RangeUnit) Values() []string {
	return []string{string(RangeValue), string(RangeCharacters), string(RangeBytes), string(RangeItems)}
}

// The units a Range counts in.
const (
	RangeValue      RangeUnit = "value"
	RangeCharacters RangeUnit = "characters"
	RangeBytes      RangeUnit = "bytes"
	RangeItems      RangeUnit = "items"
)

// maxSafe is the largest integer a JavaScript number holds exactly, 2^53 - 1,
// so a bound past it would reach a browser client changed.
const maxSafe = 1<<53 - 1

// maxElement is the most bytes one bracketed path element may hold.
const maxElement = 128

// Range is the bounds a FieldRange refusal broke. A nil bound is none.
type Range struct {
	Min *int64
	Max *int64
	Of  RangeUnit
}

// Valid reports whether r counts in one of the four units, each bound is
// within ±(2^53 - 1), and Min is not above Max.
func (r Range) Valid() bool {
	switch r.Of {
	case RangeValue, RangeCharacters, RangeBytes, RangeItems:
	default:
		return false
	}
	for _, b := range [2]*int64{r.Min, r.Max} {
		if b != nil && (*b > maxSafe || *b < -maxSafe) {
			return false
		}
	}
	return r.Min == nil || r.Max == nil || *r.Min <= *r.Max
}

// Field is one refused part of a request: its path, the code saying why, and
// the bounds broken when that code is FieldRange. It holds facts and no words.
//
// Path is one or more member segments joined by ".", each the wire name a row
// declares: an ASCII letter then ASCII letters, digits and "_", case kept
// ("expirationTime"). Each segment is optionally followed by one
// or more elements "[...]" of 1 to 128 bytes of valid UTF-8 with no "[", "]",
// "/" or control character: a list index, a list item's id or a map key, as in
// "items[2].key" or "custom[host.reenrol_required]".
type Field struct {
	Range *Range
	Path  string
	Code  Code
}

// Valid reports whether f's code is in Code's grammar, its path is in Path's
// grammar, and its Range is valid and set only on a FieldRange code.
func (f Field) Valid() bool {
	if !f.Code.Valid() || !validPath(f.Path) {
		return false
	}
	return f.Range == nil || (f.Code == FieldRange && f.Range.Valid())
}

// validPath reports whether p is in Field.Path's grammar.
func validPath(p string) bool {
	i := 0
	for {
		if !member(p, &i) {
			return false
		}
		for i < len(p) && p[i] == '[' {
			if !element(p, &i) {
				return false
			}
		}
		if i == len(p) {
			return true
		}
		if p[i] != '.' {
			return false
		}
		i++
	}
}

// member advances *i past one member segment of p and reports whether one
// was there.
func member(p string, i *int) bool {
	if *i >= len(p) || !letter(p[*i]) {
		return false
	}
	for *i++; *i < len(p); *i++ {
		switch b := p[*i]; {
		case letter(b), b >= '0' && b <= '9', b == '_':
		default:
			return true
		}
	}
	return true
}

// letter reports whether b is an ASCII letter.
func letter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// element advances *i past one bracketed element of p, starting at its "[",
// and reports whether it was well formed.
func element(p string, i *int) bool {
	start := *i + 1
	for j := start; j < len(p); {
		r, size := utf8.DecodeRuneInString(p[j:])
		switch {
		case r == ']':
			*i = j + 1
			n := j - start
			return n >= 1 && n <= maxElement
		case r == utf8.RuneError && size == 1, r == '[', r == '/', control(r):
			return false
		}
		j += size
	}
	return false
}

// FieldErrors is a refusal of fields, for a domain to return without naming
// any wire type. Return it only when it holds a field: an empty FieldErrors is
// still a non-nil error. Its text is a count, since a path can hold a map key
// the client chose and the text reaches logs.
type FieldErrors []Field

func (fs FieldErrors) Error() string {
	if len(fs) == 1 {
		return "errcode: 1 field refused"
	}
	return "errcode: " + strconv.Itoa(len(fs)) + " fields refused"
}

// control reports whether r is a control character, Unicode's Cc: C0, DEL
// and C1.
func control(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f)
}
