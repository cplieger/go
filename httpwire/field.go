package httpwire

import (
	"net/http"
	"strings"

	"github.com/cplieger/go/httpwire/internal/field"
)

// fieldValue is one field an answer's write path owns: the value it sends
// alone, or none when value is empty.
type fieldValue struct{ name, value string }

// takeOver readies h, an answer's header, where httpwire takes it over
// from what runs in front of it: ServeHTTP, WriteError and a listener
// responder each call it before they read or write h. Every spelling of a
// field is merged into its canonical key (package field), so a later put
// replaces the field it names, and no Content-Length or Transfer-Encoding
// set in front stays, since the answer's own framing is the writer's, its
// producer's or net/http's.
func takeOver(h http.Header) {
	put(h, fieldValue{headerContentLength, ""}, fieldValue{headerTransferEncoding, ""})
}

// put sets each field of fs on h, an answer's header, to its value alone
// under its canonical key, or deletes it for an empty value: no value set
// before, under any spelling, goes out beside the one put sets. It is the
// only way httpwire writes a field a write path owns
// (TestAnAnswerFieldIsWrittenThroughPut); WriteError's
// httpserver.WriteJSONStatus then sets the Content-Type put set, to the
// same value.
func put(h http.Header, fs ...fieldValue) {
	field.Canonicalize(h)
	for _, f := range fs {
		if f.value == "" {
			h.Del(f.name)
		} else {
			h.Set(f.name, f.value)
		}
	}
}

// dropTrailers removes every trailer from h, an answer's header, so no
// answer httpwire sends carries one, on HTTP/1.1 or HTTP/2: the Trailer
// declaration under every spelling, and each key under http.TrailerPrefix,
// the one spelling net/http sends as a trailer. The row writer calls it as
// the final headers go out and once the API's handler returned, and
// WriteError as its envelope goes out.
func dropTrailers(h http.Header) {
	field.Delete(h, "Trailer")
	for k := range h {
		if strings.HasPrefix(k, http.TrailerPrefix) {
			delete(h, k)
		}
	}
}
