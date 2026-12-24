package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

// Page is the paging part of a list call's input. Embed it.
type Page struct {
	// At most so many items; 50 when left out.
	Limit int `query:"limit,optional" min:"1" max:"200"`
	// The next of the page before; left out for the first page.
	Next string `query:"next,optional" max:"2048"`
	// Position is where the page starts, as the handler named it in the
	// page before; "" at the start.
	Position string
	question string
}

// List is the answer of a list call.
type List[T any] struct {
	Items []T `json:"items"`
	// All items that match, left out when they were not counted.
	Total *int `json:"total,omitempty"`
	// Send it to get the next page; null on the last one. The handler puts
	// the position after its last item here.
	Next *string `json:"next"`
}

type pageAnswer interface{ page(question string) any }

func (l List[T]) page(question string) any {
	if l.Next != nil {
		n := question + "." + *l.Next
		l.Next = &n
	}
	if l.Items == nil {
		l.Items = []T{}
	}
	return l
}

// question is a short mark of what was asked: the call, its address and its
// filters. It keeps a next from being used for another question. It is no
// secret and gives no right.
func question(c *Call, r *http.Request) string {
	q := r.URL.Query()
	q.Del("next")
	q.Del("limit")
	sum := sha256.Sum256([]byte(c.Name + "\n" + r.URL.EscapedPath() + "\n" + q.Encode()))
	return hex.EncodeToString(sum[:6])
}

// special finds the parts of In that change how the call runs.
func (in *input) special(c *Call) (errs []error) {
	for i := range in.typ.NumField() {
		f := in.typ.Field(i)
		switch f.Type {
		case reflect.TypeFor[Page]():
			in.page = f.Index
		case reflect.TypeFor[IfMatch]():
			in.match = f.Index
		}
	}
	read := c.Method == http.MethodGet
	if in.page != nil && !read || read && (in.match != nil || in.body != nil) {
		errs = append(errs, errors.New("a list is a GET; a Body or IfMatch needs a write"))
	}
	return errs
}

// fill sets the special parts of In.
func fill(r *http.Request, c *Call, in reflect.Value) error {
	if c.in.page != nil {
		p := in.FieldByIndex(c.in.page).Addr().Interface().(*Page)
		if p.Limit == 0 {
			p.Limit = 50
		}
		p.question = question(c, r)
		if p.Next != "" {
			asked, pos, ok := strings.Cut(p.Next, ".")
			if !ok || asked != p.question || pos == "" {
				return Refuse(InvalidNext, "")
			}
			p.Position = pos
		}
	}
	if c.in.match != nil {
		tag, ok := strings.CutPrefix(r.Header.Get("If-Match"), `"`)
		tag, end := strings.CutSuffix(tag, `"`)
		if !ok || !end || tag == "" || len(r.Header.Values("If-Match")) != 1 {
			return Refuse(TagNeeded, "")
		}
		in.FieldByIndex(c.in.match).SetString(tag)
	}
	return nil
}

// good is a finished good answer.
type good struct {
	status int
	tag    string
	body   []byte
}

func (g good) write(w http.ResponseWriter) {
	if g.tag != "" {
		w.Header().Set("ETag", g.tag)
	}
	write(w, g.status, g.body)
}

// hold counts who's open calls and everybody's.
func (a *API) hold(who *Who) (func(), error) {
	id := ""
	if who != nil {
		id = url.QueryEscape(who.ID)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held[id] >= a.HoldsPerCaller || a.holds >= a.Holds {
		e := Refuse(TooManyWaiting, "")
		e.RetryAfter = time.Second
		e.Detail = map[string]any{"max": a.HoldsPerCaller}
		return nil, e
	}
	a.held[id]++
	a.holds++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.holds--
		if a.held[id]--; a.held[id] == 0 {
			delete(a.held, id)
		}
	}, nil
}

// held is a held call's context: it ends after c.Hold, with the caller's
// credential or rights, or when the server stops.
func (a *API) heldContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, d)
	off := []func() bool{context.AfterFunc(a.stopCtx, cancel)}
	if who := Caller(ctx); who != nil && who.Context != nil {
		off = append(off, context.AfterFunc(who.Context, cancel))
	}
	return ctx, func() {
		for _, f := range off {
			f()
		}
		cancel()
	}
}

// ended says why a held call ended early, nil when it did not.
func (a *API) ended(ctx context.Context) error {
	who := Caller(ctx)
	switch {
	case a.stopCtx.Err() != nil:
		e := Refuse(Stopping, "")
		e.RetryAfter = time.Second
		return e
	case who != nil && who.Context != nil && who.Context.Err() != nil:
		return Refuse(SignInNeeded, "")
	}
	return nil
}
