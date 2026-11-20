package httpwire_test

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/cplieger/go/httpwire"
)

func envelopeEqual(a, b httpwire.Envelope) bool {
	if (a.Upstream == nil) != (b.Upstream == nil) || a.Upstream != nil && *a.Upstream != *b.Upstream {
		return false
	}
	return a.Code == b.Code && a.Message == b.Message && a.Remediation == b.Remediation &&
		a.Reason == b.Reason && a.RequestID == b.RequestID && a.RetryAfterMS == b.RetryAfterMS &&
		slices.Equal(a.Fields, b.Fields) && sameDetail(a.Detail, b.Detail)
}

// sameDetail reports whether a and b are both absent or one JSON value.
func sameDetail(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
