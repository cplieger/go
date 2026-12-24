package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Once in a write's input makes a repeat safe: a caller that got no answer
// sends the same request with the same Idempotency-Key again. Within ten
// minutes it gets the first answer, and nothing runs twice. The work also goes
// on when the caller's line breaks. It is "" when the caller sent no such
// header; then nothing is remembered. A refusal under 500 is not remembered
// either: nothing was done, so the same request may be tried again.
//
// The memory ends with the process. Work that must not run twice even then
// keeps the value, or a number of its own, with what it saves.
type Once string

const (
	onceHeader = "Idempotency-Key"
	onceFor    = 10 * time.Minute
	onceEach   = 1000 // answers remembered per caller; one more is refused, or an early one could run again
)

// The refusals of a call with Once.
var (
	RepeatDiffers     = Code{"repeat_differs", 422, "This Idempotency-Key belongs to another request. Make a new one for each new request.", nil}
	TooManyRepeatable = Code{"too_many_repeatable", 429, "Too many requests with an Idempotency-Key within ten minutes. Wait some minutes.", nil}
)

// remembered is a request that runs or ran.
type remembered struct {
	by               *otherGuard // two guards may know two people under one ID
	who, call, value string
	asked            [sha256.Size]byte
	granted          []string      // what the work was allowed beside the call's permission
	done             chan struct{} // closed once good and err stand
	good             good
	err              error
	at               time.Time // when it was done; guarded by API.mu
}

// once runs the work, or waits for the same request that runs already.
func (a *API) once(x *exchange, value string, work func(context.Context) (good, error)) (good, error) {
	p := &remembered{by: a.other(x.ctx), who: Caller(x.ctx).ID, call: x.call.Name, value: value, done: make(chan struct{}), err: errors.New("the first try of this request broke off")}
	asked := []string{x.r.URL.RequestURI(), x.r.Header.Get("If-Match")}
	for _, f := range x.call.in.header {
		asked = append(asked, x.r.Header.Get(f.name))
	}
	p.asked = sha256.Sum256([]byte(strings.Join(append(asked, string(x.body)), "\n")))
	first, err := a.remember(p)
	switch {
	case err != nil:
		return good{}, err
	case first != p && first.asked != p.asked:
		return good{}, Refuse(RepeatDiffers, "")
	case first != p:
		return a.wait(x, first)
	}
	defer func() { // also after a panic
		a.mu.Lock()
		p.at = time.Now()
		if e := a.refusalOf(x.call, p.err); e != nil && e.Code.Status < 500 {
			a.past = slices.DeleteFunc(a.past, func(q *remembered) bool { return q == p })
		}
		a.mu.Unlock()
		close(p.done)
	}()
	ctx := context.WithoutCancel(x.ctx) // the work goes on when the line breaks
	var end context.CancelFunc
	if x.call.Hold > 0 {
		ctx, end = a.heldContext(ctx, x.call.Hold)
	} else {
		ctx, end = context.WithTimeout(ctx, onceFor)
	}
	defer end()
	if p.good, p.err = work(ctx); p.err != nil && x.call.Hold > 0 {
		p.err = cmp.Or(a.ended(ctx), p.err)
	}
	p.granted = x.granted
	return p.good, p.err
}

// remember answers the request p repeats, or p itself.
func (a *API) remember(p *remembered) (*remembered, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.past = slices.DeleteFunc(a.past, func(q *remembered) bool { return !q.at.IsZero() && time.Since(q.at) > onceFor })
	mine := 0
	for _, q := range a.past {
		if q.who != p.who || q.by != p.by {
			continue
		}
		if q.call == p.call && q.value == p.value {
			return q, nil
		}
		mine++
	}
	if mine >= onceEach {
		e := Refuse(TooManyRepeatable, "")
		e.RetryAfter = time.Minute
		return nil, e
	}
	a.past = append(a.past, p)
	return p, nil
}

func (a *API) wait(x *exchange, first *remembered) (good, error) {
	done, err := a.hold(Caller(x.ctx), x.r)
	if err != nil {
		return good{}, err
	}
	defer done()
	ctx, end := a.heldContext(x.ctx, onceFor)
	defer end()
	select {
	case <-first.done:
		for _, permission := range first.granted { // it may be gone since
			if err := May(x.ctx, permission); err != nil {
				return good{}, err
			}
		}
		return first.good, first.err
	case <-ctx.Done():
		if err := a.ended(ctx); err != nil {
			return good{}, err
		}
		return good{}, ctx.Err()
	}
}

// onceOf is the caller's value, "" when none was sent.
func onceOf(r *http.Request) (string, error) {
	v := r.Header.Values(onceHeader)
	if len(v) == 0 {
		return "", nil
	}
	if s := v[0]; len(s) > 2 && s[0] == '"' && s[len(s)-1] == '"' { // as the draft standard writes it
		v[0] = s[1 : len(s)-1]
	}
	if _, err := quoted(v[0]); err != nil || len(v) > 1 || len(v[0]) > 200 {
		return "", &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: []Field{{Path: "header." + onceHeader, Code: "malformed"}}}
	}
	return v[0], nil
}
