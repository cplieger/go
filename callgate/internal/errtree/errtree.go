// Package errtree finds an error in a wrapped error's tree.
package errtree

// Find returns the first error of type T in err's tree that match accepts,
// in errors.As's order: each error is itself a T, or its own As method
// gives one, before its Unwrap() error or Unwrap() []error children are
// walked depth first. httpclient's LogSafeError keeps the error it reduces
// behind its As alone.
func Find[T error](err error, match func(T) bool) (T, bool) {
	if t, ok := err.(T); ok && match(t) { //nolint:errorlint // Find walks the tree itself
		return t, true
	}
	if a, ok := err.(interface{ As(any) bool }); ok { //nolint:errorlint // Find walks the tree itself
		var t T
		if a.As(&t) && match(t) {
			return t, true
		}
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
	}
	var zero T
	return zero, false
}
