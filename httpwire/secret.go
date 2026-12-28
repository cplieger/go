package httpwire

import (
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"

	"github.com/cplieger/go/masked"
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

// secretsAs writes each Secret as the JSON of say, for comparing what is stored with
// what is sent: never by its text, or the answer would tell whether a guess
// was right.
func secretsAs(say func(secretText) string) jsonv2.Options {
	return jsonv2.WithMarshalers(jsonv2.MarshalFunc(func(s secretText) ([]byte, error) { return []byte(say(s)), nil }))
}
