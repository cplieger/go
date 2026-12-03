package httpwire

import (
	"net/http"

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
	version   string
	id        string
	cacheable bool
	sent      bool
}

func (w *commitWriter) WriteHeader(code int) {
	if !w.sent && code >= http.StatusOK {
		w.sent = true
		w.commit(code)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *commitWriter) commit(code int) {
	h := w.Header()
	h.Set(headerWireVersion, w.version)
	h.Set(httpserver.HeaderRequestID, w.id)
	h.Del(headerAccountHint)
	kept := w.cacheable && (code/100 == 2 || code == http.StatusNotModified)
	if hint, ok := w.hint.current(); ok && !kept {
		h.Set(headerAccountHint, sfString(hint))
	}
	switch {
	case !kept || h.Values("Set-Cookie") != nil:
		h.Set("Cache-Control", "no-store")
	case h.Get("Cache-Control") == "":
		h.Set("Cache-Control", "private, no-cache")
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

func (w *commitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
