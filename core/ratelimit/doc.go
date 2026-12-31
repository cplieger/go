// Package ratelimit admits authentication attempts against sliding windows
// of failures per IP key and per account, and counts sign-ins per known
// browser, requests on anonymous routes per IP key and lookups per account. What it guarantees is a bound
// on failed attempts, and on what it counts, per window, per key, under
// the key rules of IPKey, UserKey, NameKey, RawNameKey and IdentityKey,
// for the Config.MaxEntries
// keys each dimension used most recently; its windows live in memory and
// reset on restart.
//
// An account is keyed by its user's ID (UserKey), never by a name a rename
// could free for another user; a typed name no user holds keys as itself
// (NameKey). An attempt from a browser the caller knows as the user's is not in
// the account's window: the caller counts it on that browser, as OWASP's
// device-cookie protocol has it (https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies),
// so guessing at the account from elsewhere leaves that browser working. The
// caller keeps the browsers and issues their cookies; ratelimit has only the ID.
//
// A Bucket is one token bucket for a single loop that owns it, such as a
// connection's read loop, with no key map and no lock.
//
// The package logs nothing: what an operator should hear about, a dimension
// forgetting keys at their limit, reaches the caller as an Eviction.
package ratelimit
