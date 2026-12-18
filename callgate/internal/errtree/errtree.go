// Package errtree finds an error in a wrapped error's tree.
package errtree

// Find returns the first non-nil T in err's tree that match accepts, in
// errors.As's order: each error itself, then the T its own As method gives,
// then its Unwrap() error or Unwrap() []error children, depth first.
func Find[E any, T interface {
	*E
	error
}](err error, match func(T) bool) (T, bool) {
	if t, ok := err.(T); ok && t != nil && match(t) { //nolint:errorlint // Find walks the tree itself
		return t, true
	}
	if a, ok := err.(interface{ As(any) bool }); ok { //nolint:errorlint // Find walks the tree itself
		var t T
		if a.As(&t) && t != nil && match(t) {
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
	return nil, false
}
