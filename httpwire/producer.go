package httpwire

import (
	"bytes"
	"net/http"
	"strconv"
	"time"
)

// heldWriter is what a Raw or Redirect handler writes through. It holds an
// answer's final headers until its first body byte (a HEAD's and a
// bodiless status's until finish), a declared Content-Length's last byte,
// refusing a write past it, and on a SetsCredential row the whole answer,
// until finish, which runs only once the producer returned without
// failing: so a failed producer's answer is never complete and its
// credential never set. It has no Unwrap.
type heldWriter struct {
	w        http.ResponseWriter // the API's writer beneath
	last     []byte              // the declared length's last byte, once written
	staged   bytes.Buffer
	left     int64 // bytes to the declared length
	status   int
	stage    bool // a SetsCredential row: hold the whole answer
	head     bool // a HEAD: hold the final headers until finish
	sent     bool // the final headers went out
	declared bool // the answer declared its Content-Length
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
	switch {
	case h.stage:
		return h.staged.Write(p)
	case h.head:
		return len(p), nil
	case !bodyAllowed(h.status):
		return 0, http.ErrBodyNotAllowed
	case len(p) == 0:
		return 0, nil
	}
	h.send()
	switch {
	case !h.declared:
		return h.w.Write(p)
	case h.left == 0:
		return 0, http.ErrContentLength
	case int64(len(p)) < h.left:
		h.left -= int64(len(p))
		return h.w.Write(p)
	}
	// h.left is at most len(p) here; slicing by it and taking the length
	// keeps the count an int without a narrowing conversion.
	k := len(p[:h.left]) - 1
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
	// A producer's Transfer-Encoding could make the answer close-delimited,
	// whose abort reads as a clean end; net/http chunks it instead.
	deleteFold(h.w.Header(), "Transfer-Encoding")
	h.w.WriteHeader(h.status)
	if n, err := strconv.ParseInt(h.w.Header().Get("Content-Length"), 10, 64); err == nil && n > 0 {
		h.left, h.declared = n, true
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

// finish sends what is held, the 200 net/http would send when nothing is,
// aborting when the held last byte does not go out.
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
		if _, err := h.w.Write(h.last); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

// bodyAllowed reports whether a final status carries a body (RFC 9110
// sections 15.3.5 and 15.4.5).
func bodyAllowed(code int) bool {
	return code != http.StatusNoContent && code != http.StatusNotModified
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
