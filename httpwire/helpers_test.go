package httpwire_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
)

func envelopeEqual(a, b httpwire.Envelope) bool {
	if (a.Upstream == nil) != (b.Upstream == nil) || a.Upstream != nil && *a.Upstream != *b.Upstream {
		return false
	}
	return a.Code == b.Code && a.Message == b.Message && a.Remediation == b.Remediation &&
		a.Reason == b.Reason && a.RequestID == b.RequestID && a.RetryAfterMS == b.RetryAfterMS &&
		slices.EqualFunc(a.Fields, b.Fields, fieldEqual) && sameDetail(a.Detail, b.Detail)
}

// sameDetail reports whether a and b are both absent or one JSON value.
func sameDetail(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// jsonSame reports whether a is the JSON value want spells; a want that is
// no JSON fails the test.
func jsonSame(t *testing.T, a, want []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		return false
	}
	if err := json.Unmarshal(want, &y); err != nil {
		t.Fatalf("a want that is no JSON: %s", want)
	}
	return reflect.DeepEqual(x, y)
}

// fieldEqual compares two field errors by value, their ranges included.
func fieldEqual(a, b httpwire.FieldError) bool {
	if (a.Range == nil) != (b.Range == nil) || a.Range != nil && !rangeEqual(*a.Range, *b.Range) {
		return false
	}
	return a.Path == b.Path && a.Code == b.Code && a.Message == b.Message
}

func rangeEqual(a, b httpwire.FieldRange) bool {
	same := func(x, y *int64) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.Of == b.Of && same(a.Min, b.Min) && same(a.Max, b.Max)
}
