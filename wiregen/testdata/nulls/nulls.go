// Package nulls provides fixtures for httpwire.Null members, whose JSON null
// is a value in both directions.
package nulls

import "github.com/cplieger/go/httpwire"

// ExpiryMs is a Push API expirationTime in milliseconds.
type ExpiryMs int64

// Range bounds ExpiryMs to the integers a JavaScript number holds exactly.
func (ExpiryMs) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// Subscribe carries a required Null and an optional one.
type Subscribe struct {
	Expires httpwire.Null[ExpiryMs]  `json:"expiration_time"`
	Maybe   *httpwire.Null[ExpiryMs] `json:"maybe"`
}

// NullList holds a Null of a slice, whose nil V encodes as null.
type NullList struct {
	L httpwire.Null[[]string] `json:"l"`
}

// NullQuery is a query with a Null field.
type NullQuery struct {
	Since httpwire.Null[ExpiryMs] `json:"since"`
}

// NullConst pins a Null to one value.
type NullConst struct {
	K httpwire.Null[string] `json:"k" wiregen:"const=a"`
}
