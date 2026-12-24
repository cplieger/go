package httpclient

import (
	"context"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetryAfterCap is the longest wait a server can ask of [GetBytes], [Do] and the
// retrying transport. A rate limit under [WithRateLimitRetry] has its own.
const RetryAfterCap = 60 * time.Second

// ParseRetryAfter reads a Retry-After header, seconds or a date, and returns at
// most [RetryAfterCap]. A header that is missing, malformed or past gives 0.
func ParseRetryAfter(h string) time.Duration { return min(parseRetryAfter(h), RetryAfterCap) }

// ParseRetryAfterResponse is [ParseRetryAfter] of a response's header without the
// cap. The server chose the wait: put a limit on it before you wait.
func ParseRetryAfterResponse(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	return parseRetryAfter(resp.Header.Get("Retry-After"))
}

func parseRetryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if len(h) > 64 {
		return 0 // longer than any date; the parsers copy it into their errors
	}
	if seconds, err := strconv.ParseInt(h, 10, 64); err == nil {
		return time.Duration(max(0, min(seconds, math.MaxInt64/int64(time.Second)))) * time.Second
	}
	if at, err := http.ParseTime(h); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

// JitteredBackoff returns a random wait between half of d and d, so that many
// clients of one failed server do not come back at the same moment.
func JitteredBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	half := d / 2
	return half + rand.N(half+1) //nolint:gosec // G404: jitter, not a secret
}

// SafeDouble doubles d and stops at the longest duration there is.
func SafeDouble(d time.Duration) time.Duration {
	if d > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return max(d, d*2)
}

// SleepCtx waits for d, or less when ctx ends, and returns ctx.Err(). A ctx that
// has ended is told for a d of 0 too.
func SleepCtx(ctx context.Context, d time.Duration) error {
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	return ctx.Err()
}

// ContextWithDefaultTimeout gives ctx the timeout def when it has no deadline of
// its own. A deadline the caller set is neither shortened nor extended, and a def
// of 0 or less sets none. Call cancel in every case.
func ContextWithDefaultTimeout(ctx context.Context, def time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok || def <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, def)
}
