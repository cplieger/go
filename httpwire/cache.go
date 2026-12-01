package httpwire

import "net/http"

// cacheWriter sets every answer's Cache-Control as its status is sent:
// no-store (RFC 9111 section 5.2.2.5), except a Cacheable row's 2xx and
// 304, which keep the handler's policy or get "private, no-cache".
type cacheWriter struct {
	http.ResponseWriter
	cacheable bool
	sent      bool
}

func (w *cacheWriter) WriteHeader(code int) {
	if !w.sent && code >= http.StatusOK {
		w.sent = true
		h := w.Header()
		switch {
		case !w.cacheable || code/100 != 2 && code != http.StatusNotModified:
			h.Set("Cache-Control", "no-store")
		case h.Get("Cache-Control") == "":
			h.Set("Cache-Control", "private, no-cache")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *cacheWriter) Write(p []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// FlushError keeps a stream flushable through the wrap.
func (w *cacheWriter) FlushError() error {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *cacheWriter) Flush() { _ = w.FlushError() }

func (w *cacheWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
