package chartdata

import "github.com/cplieger/go/core/jsonx"

// UnixMilli is an instant on the wire in Unix milliseconds, as
// time.Time.UnixMilli gives it, and a number in TypeScript.
type UnixMilli int64

// Range bounds a UnixMilli to ±jsonx.MaxSafeInteger (2^53-1), the integers a JavaScript number
// holds exactly, about 285,000 years either side of 1970: a decoder generated
// from WireTypes refuses an instant past it, which this package does not
// check.
func (UnixMilli) Range() (lo, hi int64) { return -jsonx.MaxSafeInteger, jsonx.MaxSafeInteger }
