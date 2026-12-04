package httpwire

import (
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/httpserver/v2"
)

// commitWriter is the API's outermost writer. As an answer's final status
// is sent (WriteHeader, an implicit Write or a Flush) it sets, over any
// value a handler or wrapper left, Wire-Version, the request's
// X-Request-Id, the resolved principal's Account-Hint and Cache-Control:
// no-store (RFC 9111 sections 3 and 5.2.2.5). A Cacheable row's 2xx and 304
// carry no hint, which a cache would hand the next account, and keep the
// handler's policy, "private, no-cache" when it sets none, unless they set
// a cookie.
type commitWriter struct {
	http.ResponseWriter
	hint      *hintCell
	log       func(msg string)
	version   string
	id        string
	cacheable bool
	sent      bool
}

// ownedHeaders are the fields commit owns, matched in any case.
var committedHeaders = []string{headerWireVersion, httpserver.HeaderRequestID, headerAccountHint, "Cache-Control"}

func isOwned(name string) bool {
	return slices.ContainsFunc(committedHeaders, func(o string) bool { return strings.EqualFold(o, name) })
}

// WriteHeader sends no informational answer, since its fields would leave
// before commit stamps any, and logs a 101: no row switches protocols.
func (w *commitWriter) WriteHeader(code int) {
	switch {
	case code == http.StatusSwitchingProtocols:
		w.log("httpwire: a handler wrote 101 Switching Protocols, which no row takes; not sent")
		return
	case code < http.StatusOK:
		return
	case !w.sent:
		w.sent = true
		w.commit(code)
	}
	w.ResponseWriter.WriteHeader(code)
}

// commit removes every spelling of the owned fields, as headers and as
// trailers, before setting them.
func (w *commitWriter) commit(code int) {
	h := w.Header()
	var policy []string
	cookie := false
	for k, v := range h {
		switch name, trailer := cutFold(k, http.TrailerPrefix); {
		case trailer && isOwned(name):
			delete(h, k)
		case strings.EqualFold(k, "Set-Cookie"):
			cookie = true
		case strings.EqualFold(k, "Trailer"):
			h[k] = declaredTrailers(v)
		case isOwned(k):
			if strings.EqualFold(k, "Cache-Control") {
				policy = append(policy, v...)
			}
			delete(h, k)
		}
	}
	h.Set(headerWireVersion, w.version)
	h.Set(httpserver.HeaderRequestID, w.id)
	kept := w.cacheable && (code/100 == 2 || code == http.StatusNotModified)
	if hint, ok := w.hint.current(); ok && !kept {
		h.Set(headerAccountHint, sfString(hint))
	}
	switch {
	case !kept || cookie:
		h.Set("Cache-Control", "no-store")
	case len(policy) == 0:
		h.Set("Cache-Control", "private, no-cache")
	default:
		h["Cache-Control"] = policy
	}
}

// declaredTrailers is a Trailer field's names without the owned ones.
func declaredTrailers(vs []string) []string {
	var out []string
	for _, v := range vs {
		for name := range strings.SplitSeq(v, ",") {
			if name = strings.TrimSpace(name); name != "" && !isOwned(name) {
				out = append(out, name)
			}
		}
	}
	return out
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// end runs once the API's handler returned: it sends the 200 net/http
// would for an answer with no final status, and drops an owned field set
// as a trailer after commit.
func (w *commitWriter) end() {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	h := w.Header()
	for k := range h {
		if name, trailer := cutFold(k, http.TrailerPrefix); trailer && isOwned(name) {
			delete(h, k)
		}
	}
}

func (w *commitWriter) Write(p []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// FlushError keeps a stream flushable through the wrap.
func (w *commitWriter) FlushError() error {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *commitWriter) Flush() { _ = w.FlushError() }

// Unwrap reaches the connection's writer for the API's own wrappers;
// every writer a handler, a guard or a mount holds hides it.
func (w *commitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
