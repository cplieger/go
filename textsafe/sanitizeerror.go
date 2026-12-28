package textsafe

import "fmt"

// defaultErrorBytes is SanitizeError's cap where the caller names none.
const defaultErrorBytes = 1024

// SanitizeError returns err with a text that is safe to log: one line, without the
// secrets and at most n bytes long, as [SanitizeSingleLineCapped] makes it, marker
// included. An n of zero or less is 1024. errors.Is and errors.As still find err, and
// what they find has its own text. It returns nil for a nil err.
func SanitizeError(err error, n int, marker Marker, secrets ...string) error {
	if err == nil {
		return nil
	}
	if n <= 0 {
		n = defaultErrorBytes
	}
	text, _ := SanitizeSingleLineCapped(err.Error(), n, marker, secrets...)
	return &sanitizedError{text: text, err: err}
}

type sanitizedError struct {
	err  error
	text string
}

func (e *sanitizedError) Error() string { return e.text }

func (e *sanitizedError) Unwrap() error { return e.err }

// Format gives every verb the safe text, since %+v and %#v would show err's fields.
func (e *sanitizedError) Format(f fmt.State, verb rune) {
	fmt.Fprintf(f, fmt.FormatString(f, verb), e.text)
}
