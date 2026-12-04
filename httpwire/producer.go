package httpwire

import (
	"bytes"
	"maps"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"
)

// heldWriter is what a Raw or Redirect handler and a mount write through.
// It holds an answer's final headers until its first body byte and a
// declared Content-Length's last byte, and on a SetsCredential row the
// whole answer, until finish, which runs only once the producer returned
// without panicking: so a failed producer's answer is never complete and
// its credential never set. It has no Unwrap, so a producer reaches
// nothing beneath it.
type heldWriter struct {
	w      http.ResponseWriter // the API's writer beneath
	last   []byte              // the declared length's last byte, once written
	staged bytes.Buffer
	left   int64 // bytes to the declared length; -1 with none
	status int
	stage  bool // a SetsCredential row: hold the whole answer
	sent   bool // the final headers went out
}

func (h *heldWriter) Header() http.Header { return h.w.Header() }

func (h *heldWriter) WriteHeader(code int) {
	switch {
	case code < http.StatusOK:
		h.w.WriteHeader(code)
	case h.status == 0:
		h.status = code
	}
}

func (h *heldWriter) Write(p []byte) (int, error) {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	if h.stage {
		return h.staged.Write(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	h.send()
	if h.left <= 0 || int64(len(p)) < h.left {
		h.left -= int64(len(p))
		return h.w.Write(p)
	}
	k := int(h.left) - 1
	if n, err := h.w.Write(p[:k]); err != nil {
		return n, err
	}
	h.last, h.left = []byte{p[k]}, 0
	if k+1 < len(p) {
		return k + 1, http.ErrContentLength
	}
	return len(p), nil
}

// send writes the held final headers, reading the length they declare.
func (h *heldWriter) send() {
	if h.sent {
		return
	}
	h.sent = true
	h.w.WriteHeader(h.status)
	h.left = -1
	if n, err := strconv.ParseInt(h.w.Header().Get("Content-Length"), 10, 64); err == nil && n > 0 {
		h.left = n
	}
}

// FlushError sends what is written past the held headers and byte.
func (h *heldWriter) FlushError() error {
	if h.stage || !h.sent {
		return nil
	}
	return http.NewResponseController(h.w).Flush()
}

func (h *heldWriter) Flush() { _ = h.FlushError() }

func (h *heldWriter) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(h.w).SetReadDeadline(t)
}

func (h *heldWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(h.w).SetWriteDeadline(t)
}

func (h *heldWriter) EnableFullDuplex() error {
	return http.NewResponseController(h.w).EnableFullDuplex()
}

// finish sends what is held, the 200 net/http would send when nothing is.
func (h *heldWriter) finish() {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	if h.stage {
		h.stage = false
		h.send()
		_, _ = h.w.Write(h.staged.Bytes())
		return
	}
	h.send()
	if h.last != nil {
		_, _ = h.w.Write(h.last)
	}
}

// discard drops what is held, reporting false when headers already went
// out, so the answer can no longer be replaced.
func (h *heldWriter) discard() bool {
	if h.sent {
		return false
	}
	h.status, h.last, h.stage = 0, nil, false
	h.staged.Reset()
	return true
}

// produce runs a mount's handler through h: finished on return, and on a
// panic answered internal_error while nothing went out, else aborted.
func (a *API) produce(h *heldWriter, r *http.Request, ep *Endpoint, next http.Handler) {
	pre := h.Header().Clone()
	defer func() {
		v := recover()
		switch v {
		case nil:
			h.finish()
			return
		case http.ErrAbortHandler:
			panic(v)
		}
		a.log().ErrorContext(r.Context(), "httpwire: a mount's handler panicked", "row", ep.Name, "panic", v, "stack", string(debug.Stack()))
		if !h.discard() {
			panic(http.ErrAbortHandler)
		}
		clear(h.Header())
		maps.Copy(h.Header(), pre)
		hintOf(r).unname()
		a.table.Catalog.WriteError(h, r, &Error{Code: codeInternal})
		h.finish()
	}()
	next.ServeHTTP(h, r)
}
