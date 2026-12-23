package httpwire

import (
	"reflect"
	"regexp"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
)

var instantType = reflect.TypeFor[time.Time]()

// isInstant reports whether t crosses on side as a time.Time's text, which
// the binder holds to instantProblem wherever a request or an answer
// carries one: t is time.Time, or the codec encoding/json picks for t on
// side is time.Time's, promoted through embedded values.
func isInstant(t reflect.Type, side jsonshape.Side) bool {
	if t == instantType {
		return true
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	owner, value := codecOwner(t, side)
	return value && owner == instantType
}

var instantPattern = regexp.MustCompile(PatternInstant)

// instantProblem refuses text, a time.Time's: range past MaxInstantBytes,
// pattern for any other spelling, and malformed for a day, clock time or
// offset out of its range, as parseInstant refuses each. Go's reader takes
// more than the pattern: any number of fraction digits, a one-digit hour, a
// comma before the fraction and offsets up to +24:60.
func instantProblem(text string) *errcode.Field {
	switch {
	case len(text) > MaxInstantBytes:
		hi := int64(MaxInstantBytes)
		return rangeField(&errcode.Range{Max: &hi, Of: errcode.RangeBytes})
	case !instantPattern.MatchString(text):
		return &errcode.Field{Code: errcode.FieldPattern}
	case !inRanges(text):
		return &errcode.Field{Code: errcode.FieldMalformed}
	}
	return nil
}

// inRanges reports whether s, a text PatternInstant matches, names a day of
// its month and year, an hour to 23, a minute and a second to 59 and, unless
// it ends in Z, an offset hour to 23 and minute to 59. Two ASCII digits
// compare as text in their numeric order.
func inRanges(s string) bool {
	if _, err := time.Parse(time.DateOnly, s[:len(time.DateOnly)]); err != nil {
		return false
	}
	ok := s[11:13] <= "23" && s[14:16] <= "59" && s[17:19] <= "59"
	if s[len(s)-1] == 'Z' {
		return ok
	}
	off := s[len(s)-5:]
	return ok && off[:2] <= "23" && off[3:] <= "59"
}
