package jsonx

// MaxSafeInteger is the largest integer every JSON reader keeps exactly,
// 2^53-1. An implementation may store a JSON number as an IEEE 754 binary64,
// which holds every integer in [-(2^53-1), 2^53-1] and rounds some outside it,
// so a value that must survive any reader stays within that range (RFC 8259
// section 6; RFC 7493 section 2.2, the I-JSON rule). It is untyped, so it
// bounds an int, an int64 or a uint64 field with no conversion. A page reads
// it as Number.MAX_SAFE_INTEGER.
const MaxSafeInteger = 1<<53 - 1
