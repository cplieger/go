package httpwire

import (
	"net/http"

	"github.com/cplieger/go/httpwire/internal/field"
)

// fieldValue is one field an answer's write path owns: the value it sends
// alone, or none when value is empty.
type fieldValue struct{ name, value string }

// takeOver readies h, an answer's header, where httpwire takes it over
// from what runs in front of it: ServeHTTP, WriteError and a listener
// responder each call it before they read or write h. Every spelling of a
// field is merged into its canonical key (package field), so each later
// write replaces the field it names, and no Content-Length or
// Transfer-Encoding set in front stays, since the answer's own framing is
// the writer's, its producer's or net/http's.
func takeOver(h http.Header) {
	put(h, fieldValue{headerContentLength, ""}, fieldValue{headerTransferEncoding, ""})
}

// put sets each field of fs on h, an answer's header, to its value alone
// under its canonical key, or deletes it for an empty value, and drops
// every trailer of it: no value set before, under any spelling, goes out
// beside or after the one put sets. It is the only way httpwire writes a
// field a write path owns (TestAnAnswerFieldIsWrittenThroughPut).
func put(h http.Header, fs ...fieldValue) {
	field.Canonicalize(h)
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.name
		if f.value == "" {
			h.Del(f.name)
		} else {
			h.Set(f.name, f.value)
		}
	}
	field.Untrail(h, names...)
}

// unrepeat readies h, an answer's header about to go out, so each field
// goes out once: no trailer, declared or set under http.TrailerPrefix,
// names a field h sends as a header, or a framing field. It answers the
// names h sends as headers.
func unrepeat(h http.Header) []string {
	names := field.Names(h)
	field.Untrail(h, names...)
	return names
}
