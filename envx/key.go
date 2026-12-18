package envx

import (
	"errors"
	"strconv"
)

// Key is the name of an environment variable, such as "APP_LISTEN", never its
// value. [K] takes a Go constant, and [KeyOf] a constant prefix and a bounded
// configuration name. A direct call takes nothing else, but a generic adapter
// or reflection can pass a string. To enforce key provenance, the consumer's
// Go gate checks that every K and KeyOf call is direct, with a constant first
// argument. With that check, an error, panic or log naming a variable names a
// code constant, a constant prefix with KeyOf's configuration name, or the
// _FILE companion of either. The zero Key panics on use.
type Key struct {
	name string
}

// keyName is the type of K's name and KeyOf's prefix. It is unexported, so
// in a direct call only an untyped constant converts to it:
// K(os.Getenv("X")) does not compile. Key says what else holds the rule.
type keyName string

// K returns the Key named name, a Go constant (see [Key]):
//
//	var listenKey = envx.K("APP_LISTEN")
//
// A name outside [A-Za-z_][A-Za-z0-9_]* panics, so a typo fails at once
// instead of reading a variable no deployment sets. The panic names the
// name's length and the position of its first byte outside the grammar,
// counted from 1, never the name; an empty name has its own message.
func K(name keyName) Key {
	k := Key{name: string(name)}
	k.check()
	return k
}

// maxKeyOfName is the longest configuration name KeyOf takes.
const maxKeyOfName = 32

// errKeyOfName is KeyOf's refusal. It names neither the prefix nor the name.
var errKeyOfName = errors.New("envx: KeyOf takes a name of 1 to 32 bytes of [A-Za-z0-9_] that completes the prefix into an environment variable name")

// KeyOf returns the Key prefix+name, for a key named from configuration, such
// as one secret per configured provider:
//
//	key, err := envx.KeyOf("SECRET_", strings.ToUpper(provider))
//
// prefix is a Go constant (see [Key]). name, the bounded configuration name
// a Key may hold, must be 1 to 32 bytes of [A-Za-z0-9_], and prefix+name a
// variable name; otherwise KeyOf answers an error that holds neither.
func KeyOf(prefix keyName, name string) (Key, error) {
	if name == "" || len(name) > maxKeyOfName {
		return Key{}, errKeyOfName
	}
	for i := range len(name) {
		if !nameByte(name[i], true) {
			return Key{}, errKeyOfName
		}
	}
	k := Key{name: string(prefix) + name}
	if k.badByte() >= 0 {
		return Key{}, errKeyOfName
	}
	return k, nil
}

// String returns the variable's name, for an app's own log or error. The
// zero Key panics, as in every getter.
func (k Key) String() string {
	k.validate()
	return k.name
}

// file is k's companion KEY_FILE.
func (k Key) file() Key { return Key{name: k.name + "_FILE"} }

// check panics when k is not a variable name.
func (k Key) check() {
	if k.name == "" {
		panic("envx: an empty Key is not an environment variable name")
	}
	if i := k.badByte(); i >= 0 {
		panic("envx: a Key of " + strconv.Itoa(len(k.name)) + " bytes is not an environment variable name: byte " +
			strconv.Itoa(i+1) + " breaks [A-Za-z_][A-Za-z0-9_]*")
	}
}

// validate panics on the zero Key, the only Key K and KeyOf cannot make.
// Every getter calls it before reading anything, as do String and
// MissingError's Error.
func (k Key) validate() {
	if k.name == "" {
		panic("envx: the zero Key names no environment variable; make a Key with K or KeyOf")
	}
}

// badByte is the index of the first byte of a non-empty k outside
// [A-Za-z_][A-Za-z0-9_]*, or -1. The grammar is narrower than POSIX tolerates
// on purpose, so a typo such as "app.listen" is caught instead of read as
// unset.
func (k Key) badByte() int {
	for i := range len(k.name) {
		if !nameByte(k.name[i], i > 0) {
			return i
		}
	}
	return -1
}

// nameByte reports whether c may stand in a variable name, where digits
// may not lead.
func nameByte(c byte, digitOK bool) bool {
	return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || digitOK && c >= '0' && c <= '9'
}
