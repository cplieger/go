package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"time"
)

// Once in a write's input makes a repeat safe: a caller that got no answer
// sends the same request with the same Idempotency-Key again. Within ten
// minutes it gets the first answer, and nothing runs twice. The work also goes
// on when the caller's line breaks. It is "" when the caller sent no such
// header; then nothing is remembered.
//
// The memory ends with the process. Work that must not run twice even then
// keeps the value, or a number of its own, with what it saves.
type Once string

const (
	onceHeader = "Idempotency-Key"
	onceFor    = 10 * time.Minute
	onceEach   = 100 // answers remembered per caller; the oldest goes first
)

// RepeatDiffers is the refusal of a value used for two different requests.
var RepeatDiffers = Code{"repeat_differs", 422, "This Idempotency-Key belongs to another request. Make a new one for each new request.", nil}

// remembered is a request that runs or ran.
type remembered struct {
	who, call, value string
	asked            [sha256.Size]byte
	done             chan struct{} // closed once good and err stand
	good             good
	err              error
	at               time.Time // when it was done; guarded by API.mu
}

// once runs the work, or waits for the same request that runs already.
func (a *API) once(x *exchange, value string, work func(context.Context) (good, error)) (good, error) {
	p := &remembered{who: Caller(x.ctx).ID, call: x.call.Name, value: value, done: make(chan struct{}), err: errors.New("the first try of this request broke off")}
	p.asked = sha256.Sum256([]byte(x.r.URL.RequestURI() + "\n" + x.r.Header.Get("If-Match") + "\n" + string(x.body)))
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
		a.mu.Unlock()
		close(p.done)
	}()
	ctx, end := context.WithTimeout(context.WithoutCancel(x.ctx), onceFor)
	defer end()
	p.good, p.err = work(ctx)
	return p.good, p.err
}

// remember answers the request p repeats, or p itself.
func (a *API) remember(p *remembered) (*remembered, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.past = slices.DeleteFunc(a.past, func(q *remembered) bool { return !q.at.IsZero() && time.Since(q.at) > onceFor })
	mine, oldest := 0, -1
	for i, q := range a.past {
		if q.who != p.who {
			continue
		}
		if q.call == p.call && q.value == p.value {
			return q, nil
		}
		if mine++; oldest < 0 && !q.at.IsZero() {
			oldest = i
		}
	}
	if mine >= onceEach {
		if oldest < 0 {
			return nil, tooManyWaiting(onceEach)
		}
		a.past = slices.Delete(a.past, oldest, oldest+1)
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
	ctx, end := a.heldContext(x.ctx, 0)
	defer end()
	select {
	case <-first.done:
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
	if _, err := quoted(v[0]); err != nil || len(v) > 1 || len(v[0]) > 200 {
		return "", &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: []Field{{Path: "header." + onceHeader, Code: "malformed"}}}
	}
	return v[0], nil
}
