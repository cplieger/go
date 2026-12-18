// Package errtree finds an error in a wrapped error's tree.
package errtree

// Find returns the first error of type T in err's tree that match accepts,
// walking Unwrap() error and Unwrap() []error depth first in errors.Is's
// order. An error with neither method ends its branch, after its own As
// method, if it has one, is asked for a T: httpclient's LogSafeError keeps
// the error it reduces behind As alone.
func Find[T error](err error, match func(T) bool) (T, bool) {
	if t, ok := err.(T); ok && match(t) { //nolint:errorlint // Find walks the tree itself
		return t, true
	}
	switch u := err.(type) { //nolint:errorlint // Find walks the tree itself
	case interface{ Unwrap() error }:
		return Find(u.Unwrap(), match)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if t, ok := Find(e, match); ok {
				return t, true
			}
		}
	case interface{ As(any) bool }:
		var t T
		if u.As(&t) && match(t) {
			return t, true
		}
	}
	var zero T
	return zero, false
}
