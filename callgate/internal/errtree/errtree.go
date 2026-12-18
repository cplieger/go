// Package errtree finds an error in a wrapped error's tree.
package errtree

// Walk calls visit on each error in err's tree in errors.As's order, each
// error before its Unwrap() error or Unwrap() []error children, depth first,
// and stops at the first visit that returns true, reporting whether one did.
func Walk(err error, visit func(error) bool) bool {
	if err == nil {
		return false
	}
	if visit(err) {
		return true
	}
	switch u := err.(type) { //nolint:errorlint // Walk walks the tree itself
	case interface{ Unwrap() error }:
		return Walk(u.Unwrap(), visit)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if Walk(e, visit) {
				return true
			}
		}
	}
	return false
}

// At returns the non-nil T that err itself shows and match accepts: err
// as a T, else the T its own As method gives.
func At[E any, T interface {
	*E
	error
}](err error, match func(T) bool) (T, bool) {
	if t, ok := err.(T); ok && t != nil && match(t) { //nolint:errorlint // At reads one node
		return t, true
	}
	if a, ok := err.(interface{ As(any) bool }); ok { //nolint:errorlint // At reads one node
		var t T
		if a.As(&t) && t != nil && match(t) {
			return t, true
		}
	}
	return nil, false
}

// Find returns the first T in err's tree that At finds, in Walk's order.
func Find[E any, T interface {
	*E
	error
}](err error, match func(T) bool) (T, bool) {
	var found T
	ok := Walk(err, func(e error) bool {
		t, hit := At(e, match)
		found = t
		return hit
	})
	return found, ok
}
