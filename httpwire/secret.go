package httpwire

import (
	"fmt"
	"reflect"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// Secret is a text of a request that is a secret, such as a password or an API
// key. A Request reads it into a masked.Secret, which no log and no printer
// shows; Reveal gives the text to what sends or seals it. The document says
// format password and writeOnly, and Derive refuses it in every answer.
//
// It takes up to 4,096 bytes. For another limit embed it in a type of your own
// with a Bytes method. Empty is a secret that was left out, by which a form
// says that the stored one stays.
type Secret struct{ masked.Secret }

// NewSecret is plaintext as a Request reads it, for a test.
func NewSecret(plaintext string) Secret { return Secret{masked.NewSecret(plaintext)} }

// UnmarshalText reads the text of a request.
func (s *Secret) UnmarshalText(b []byte) error {
	s.Secret = masked.NewSecret(string(b))
	return nil
}

// Bytes is the length a Secret takes.
func (Secret) Bytes() (lo, hi int) { return 0, 4096 }

func (Secret) secretText() {}

// secretText is a Secret, or a type of the app that embeds one.
type secretText interface {
	secretText()
	IsZero() bool
}

// IsSecret reports whether t is a Secret or embeds one, which the document
// marks as a password that is only written.
func IsSecret(t reflect.Type) bool { return hasMethod[secretText](t) }

// secretProblem refuses a Secret in what the API sends.
func secretProblem(t reflect.Type) string {
	if !IsSecret(t) {
		return ""
	}
	return fmt.Sprintf("type %s is a Secret, which is read from a request and never answered; answer whether one is stored", t)
}

// addressSecretProblems refuses a Secret among fields, which stand in the
// address of a request.
func addressSecretProblems(fields []textField) (out []string) {
	for _, f := range fields {
		if IsSecret(f.typ) || f.list && IsSecret(deref(f.typ.Elem())) {
			out = append(out, fmt.Sprintf("field %s is a Secret in an address, which servers, proxies and browsers keep; take it in the body or a header", f.name))
		}
	}
	return out
}

// takesSecret reports whether a request for ep can hold a Secret.
func takesSecret(ep *Endpoint) bool {
	return ep.Request != nil && reachesSecret(ep.Request, map[reflect.Type]bool{}) || ep.Headers != nil && reachesSecret(ep.Headers, map[reflect.Type]bool{})
}

// reachesSecret reports whether a Secret stands anywhere in t, by its Go types alone. So it
// also finds one that no name in JSON leads to, or in a type that reads its JSON itself:
// a guard that refuses too much is seen at once, and one that refuses too little never.
func reachesSecret(t reflect.Type, seen map[reflect.Type]bool) bool {
	if IsSecret(t) || t == reflect.TypeFor[masked.Secret]() {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return reachesSecret(t.Elem(), seen)
	case reflect.Map:
		return reachesSecret(t.Key(), seen) || reachesSecret(t.Elem(), seen)
	case reflect.Struct:
		for f := range t.Fields() {
			if reachesSecret(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// holdsSecret reports whether a value of t can hold a Secret that a request
// carries.
func holdsSecret(t reflect.Type) bool {
	return holds(t, jsonshape.SideRead, IsSecret)
}
