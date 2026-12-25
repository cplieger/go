package httpclient

import (
	"io"
	"math"
)

// maxDrain is how much of an unread body [Drain] reads.
const maxDrain = 64 << 10

// Drain reads what is left of a body, up to 64 KB, so that its connection can be
// used again at once. It waits for a server that stalls: the request's context
// bounds it.
func Drain(body io.Reader) { _, _ = io.CopyN(io.Discard, body, maxDrain) }

// DrainClose is [Drain] and then Close.
func DrainClose(body io.ReadCloser) {
	Drain(body)
	_ = body.Close()
}

// ReadLimitedBody reads body to its end and closes it. A body over limit bytes
// gives a *[ResponseTooLargeError] and no bytes. The error of a read is the
// peer's: put it through [LogSafeError] before you log it.
func ReadLimitedBody(body io.ReadCloser, limit int64) ([]byte, error) {
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, min(limit, math.MaxInt64-1)+1))
	switch {
	case err != nil:
		return nil, err
	case int64(len(data)) > limit:
		return nil, NewResponseTooLargeError(limit)
	}
	return data, nil
}
