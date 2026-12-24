package httpclient

import (
	"io"
	"math"
)

// maxDrain is how much of an unread body [Drain] reads.
const maxDrain = 64 << 10

// Drain reads what is left of a body, up to 64 KB, so that its connection can be
// used again. A body that is closed next needs none: see [DrainClose].
func Drain(body io.Reader) { _, _ = io.CopyN(io.Discard, body, maxDrain) }

// DrainClose gives up a body and its connection back. Closing does both: net/http
// reads what is left by itself, within 50 ms, so a server that stalls inside a
// body holds nobody up.
func DrainClose(body io.Closer) { _ = body.Close() }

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
