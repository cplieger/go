// Package errtree finds an error in a wrapped error's tree.
package errtree

// Find returns the first error of type T in err's tree that match accepts,
// walking Unwrap() error and Unwrap() []error depth first in errors.Is's
// order; an error with neither method, such as a cause a refusal hides, ends
// its branch.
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
	}
	var zero T
	return zero, false
}
