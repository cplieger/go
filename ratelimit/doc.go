// Package ratelimit admits authentication attempts against sliding windows
// of failures per IP key, per account and per device of an account, and
// counts requests on anonymous routes per IP key. What it guarantees is a
// bound on failed attempts, and on those requests, per window, per key,
// under the key rules of IPKey and AccountKey, for the Config.MaxEntries
// keys each dimension used most recently; its windows live in memory and
// reset on restart.
//
// An attempt from a Device the caller verified for its account counts
// against that device's own bucket, as OWASP's device-cookie protocol has
// it (https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies),
// so locking the account for untrusted clients leaves that device working.
// The caller issues and verifies the device cookie; ratelimit holds no key.
//
// A Bucket is one token bucket for a single loop that owns it, such as a
// connection's read loop, with no key map and no lock.
//
// The package logs nothing: what an operator should hear about, a dimension
// forgetting keys at their limit, reaches the caller as an Eviction.
package ratelimit
