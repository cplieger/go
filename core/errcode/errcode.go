package errcode

import "time"

// Code is the machine token in an error envelope's "code" field: the value a
// client branches on and a log query keys on.
//
// The grammar is one or more bytes drawn from a-z, 0-9 and _, in any position,
// so "host_not_allowed", "2fa_required" and "a" are all codes. No byte position
// is special and there is no length limit; a holder needing a length bound
// applies its own.
type Code string

// Valid reports whether c is in Code's grammar. It judges the token alone: what
// a caller does with a code outside the grammar is the caller's policy.
func (c Code) Valid() bool {
	if c == "" {
		return false
	}
	for i := range len(c) {
		switch b := c[i]; {
		case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '_':
		default:
			return false
		}
	}
	return true
}

// Spec is what an error code means to a client: the status it is answered with,
// one line telling a person or a script what to do next, and whether the
// refused request changed nothing, so a resend is safe.
//
// Status is HTTP's status code. A non-HTTP holder leaves it zero, and zero
// means unset rather than a status. A code is answered with one status.
//
// RetryAfter is how long a client waits when the answer itself names no time, zero for
// none. A code with status 429 needs one.
type Spec struct {
	Remediation string
	Status      int
	NoEffect    bool
	RetryAfter  time.Duration
}
