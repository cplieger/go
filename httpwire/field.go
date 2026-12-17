package httpwire

import (
	"net/http"

	"github.com/cplieger/go/httpwire/internal/field"
)

// own readies h, an answer's header, for a batch of the binder's writes of
// names: h is canonicalized (package field), and no trailer or Trailer
// declaration names one of them or a framing field, so each field the
// batch then sets goes out once, as a header under its canonical key.
// Canonicalizing first keeps an alias a handler or middleware set from
// joining the value the batch sets.
func own(h http.Header, names ...string) {
	field.Canonicalize(h)
	field.Untrail(h, names...)
}
