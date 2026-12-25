// Package masked keeps a secret out of logs and answers: a [Secret] prints
// as "[redacted]" wherever it ends up, alone or deep in something else, and
// only Reveal gives it.
package masked

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"io"
	"log/slog"
)

// Secret is a password, a token or a key. Its zero value is none.
type Secret struct {
	_ [0]func() // so == does not compile: it would compare where two texts are, use Equal
	// A pointer, because fmt calls no method on a field that is not exported:
	// there it prints the address and not the text.
	text *string
}

// NewSecret returns text as a Secret, "" as none.
func NewSecret(text string) Secret {
	if text == "" {
		return Secret{}
	}
	return Secret{text: &text}
}

// Reveal returns the text, for the one place that needs it.
func (s Secret) Reveal() string {
	if s.text == nil {
		return ""
	}
	return *s.text
}

// IsZero reports whether there is none.
func (s Secret) IsZero() bool { return s.text == nil }

// Equal compares without telling by its time how much is right. Two that are
// none are equal.
func (s Secret) Equal(o Secret) bool {
	a, b := sha256.Sum256([]byte(s.Reveal())), sha256.Sum256([]byte(o.Reveal()))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// String is "[redacted]", or "" for none.
func (s Secret) String() string {
	if s.IsZero() {
		return ""
	}
	return "[redacted]"
}

// Format prints String for every verb, also for %x and %#v.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// MarshalText is String, so JSON and XML show no more.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// LogValue is String.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }
