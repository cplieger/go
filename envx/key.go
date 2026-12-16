package envx

import "strconv"

// Key is the name of an environment variable, such as "APP_LISTEN", never its
// value. A plain string variable in a key position does not compile, though an
// untyped literal converts.
//
// A Key that is not a variable name ([A-Za-z_][A-Za-z0-9_]*, never empty)
// panics on first use, so a typo fails at once instead of reading a variable
// no deployment sets. The panic names the key's length and the position of its
// first byte outside the grammar, counted from 1, never the key, since a
// mis-built key can carry a value; an empty key has its own message.
type Key string

// validate panics when k is not a variable name. Every getter calls it before
// reading anything, so a malformed key fails at its first use.
func (k Key) validate() {
	if k == "" {
		panic("envx: an empty Key is not an environment variable name")
	}
	if i := k.badByte(); i >= 0 {
		panic("envx: a Key of " + strconv.Itoa(len(k)) + " bytes is not an environment variable name: byte " +
			strconv.Itoa(i+1) + " breaks [A-Za-z_][A-Za-z0-9_]*")
	}
}

// badByte is the index of the first byte of a non-empty k outside
// [A-Za-z_][A-Za-z0-9_]*, or -1. The grammar is narrower than POSIX tolerates
// on purpose, so a typo such as "app.listen" is caught instead of read as
// unset.
func (k Key) badByte() int {
	for i := range len(k) {
		switch c := k[i]; {
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return i
		}
	}
	return -1
}
