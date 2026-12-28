package textsafe

import (
	"strconv"
	"strings"
)

// AuthParam is one auth-param of a challenge, rendered as name="value".
type AuthParam struct {
	Name  string
	Value string
}

// Challenge is one RFC 9110 section 11.6.1 challenge for a WWW-Authenticate
// field: an auth-scheme and its auth-params, such as Bearer with
// realm="knell". It renders the header only; the response's status and body
// stay the caller's.
type Challenge struct {
	Scheme string
	Params []AuthParam
}

// String renders the challenge: the scheme, then each param as name="value"
// with the value a quoted-string, separated by ", ". It panics when the
// scheme or a param name is not an RFC 9110 token, or a value cannot be a
// quoted-string (CheckFieldValue refuses it for a control byte, invalid UTF-8
// or an invisible rune), since those come from the program, not a request.
// A value taken from outside the program is checked with CheckFieldValue
// first.
func (c Challenge) String() string {
	if !IsToken(c.Scheme) {
		panic("textsafe: challenge Scheme is not an HTTP token")
	}
	var b strings.Builder
	b.WriteString(c.Scheme)
	for i, p := range c.Params {
		if !IsToken(p.Name) {
			panic("textsafe: challenge Params[" + strconv.Itoa(i) + "].Name is not an HTTP token")
		}
		if err := checkQuotable(p.Value); err != nil {
			panic("textsafe: challenge param " + p.Name + ": " + err.Error())
		}
		if i == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteString(", ")
		}
		b.WriteString(p.Name)
		b.WriteString(`="`)
		for j := range len(p.Value) {
			if c := p.Value[j]; c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(p.Value[j])
		}
		b.WriteByte('"')
	}
	return b.String()
}

// checkQuotable refuses a value no quoted-string can carry. Unlike a whole
// field value, a quoted-string keeps edge spaces, so only the other
// CheckFieldValue reasons apply.
func checkQuotable(v string) error {
	if v == "" {
		return nil
	}
	// Wrapping the value in visible bytes takes edge spaces out of the check,
	// and the offsets are shifted back by one.
	err := CheckFieldValue("x" + v + "x")
	if fe, ok := err.(*FieldValueError); ok {
		return &FieldValueError{Err: fe.Err, Offset: fe.Offset - 1}
	}
	return err
}
