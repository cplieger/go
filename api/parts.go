package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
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
	// page before; "" at the start. The caller could have changed it, so
	// refuse with InvalidNext what cannot be a position.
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
	// How many match per value of a filter, by filter and value, counted in
	// the same moment as the list.
	Counts map[string]map[string]int `json:"counts,omitempty"`
	Freshness
}

// Freshness belongs into every answer that is a copy of somebody else's data.
// Embed it.
type Freshness struct {
	// When all of it was last read from where it comes from. What comes from
	// the sources not in missing is newer.
	AsOf *time.Time `json:"as_of,omitempty"`
	// The sources that could not be read since: something may be missing, and
	// an empty list does not mean that there is nothing.
	Missing []string `json:"missing,omitempty"`
}

type pageAnswer interface{ finish(asked Page) error }

// finish refuses what would let a caller read for ever or never come back.
func (l *List[T]) finish(asked Page) error {
	if len(l.Items) > asked.Limit {
		return fmt.Errorf("the page holds %d items, %d were asked for", len(l.Items), asked.Limit)
	}
	if l.Next == nil {
		return nil
	}
	n := asked.question + "." + *l.Next
	if *l.Next == "" || *l.Next == asked.Position || len(n) > maxNext {
		return errors.New("the position of the next page is empty, the same as before or too long")
	}
	l.Next = &n
	return nil
}

const maxNext = 2048

// question is a short mark of what was asked: the call, its address and its
// filters. It keeps a next from being used for another question. It is no
// secret and gives no right.
func question(c *Call, r *http.Request) string {
	q := r.URL.Query()
	q.Del("next")
	q.Del("limit")
	asked := []string{c.Name, r.URL.EscapedPath(), q.Encode()}
	for _, f := range c.in.header {
		asked = append(asked, r.Header.Get(f.name))
	}
	sum := sha256.Sum256([]byte(strings.Join(asked, "\n")))
	return hex.EncodeToString(sum[:6])
}

// special finds the parts of In that change how the call runs.
func (in *input) special(c *Call) (errs []error) {
	for _, f := range reflect.VisibleFields(in.typ) { // also those of an embedded struct
		switch f.Type {
		case reflect.TypeFor[Page]():
			in.page = f.Index
		case reflect.TypeFor[IfMatch]():
			in.match, in.matchFrom = f.Index, f.Tag.Get("from")
		case reflect.TypeFor[After]():
			in.after = f.Index
		case reflect.TypeFor[Once]():
			in.once = f.Index
		case reflect.TypeFor[AnyQuery]():
			in.any = f.Index
		}
	}
	read := c.Method == http.MethodGet
	if in.page != nil && !read || read && (in.match != nil || in.body != nil || in.upload) {
		errs = append(errs, errors.New("a list is a GET; a Body or IfMatch needs a write"))
	}
	if in.once != nil && (read || c.Needs == Public || c.kind != "json" && c.kind != "none" || in.upload) {
		errs = append(errs, errors.New("Once belongs to a write by somebody signed in, with JSON or nothing both ways"))
	}
	if in.any != nil && c.kind != "redirect" {
		errs = append(errs, errors.New("AnyQuery belongs to a call that answers a Redirect"))
	}
	if in.after != nil && c.kind != "stream" {
		errs = append(errs, errors.New("After belongs to a Stream"))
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
		// A proxy that compresses turns "3" into W/"3"; it is the same record.
		tag, ok := strings.CutPrefix(strings.TrimPrefix(r.Header.Get("If-Match"), "W/"), `"`)
		tag, end := strings.CutSuffix(tag, `"`)
		if !ok || !end || tag == "" || strings.Contains(tag, `"`) || len(r.Header.Values("If-Match")) != 1 {
			return Refuse(TagNeeded, "")
		}
		in.FieldByIndex(c.in.match).SetString(tag)
	}
	if c.in.once != nil {
		value, err := onceOf(r)
		if err != nil {
			return err
		}
		in.FieldByIndex(c.in.once).SetString(value)
	}
	if c.in.after != nil {
		if len(r.Header.Values("Last-Event-ID")) > 1 || len(r.URL.Query()["after"]) > 1 {
			return &Error{Code: InvalidRequest, Message: InvalidRequest.About, Fields: []Field{{Path: "query.after", Code: "repeated"}}}
		}
		in.FieldByIndex(c.in.after).SetString(cmp.Or(r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after")))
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

func tooManyWaiting(most int) error {
	e := Refuse(TooManyWaiting, "")
	e.RetryAfter = time.Second
	e.Detail = map[string]any{"max": most}
	return e
}

// hold counts who's open calls and everybody's.
func (a *API) hold(who *Who, r *http.Request) (func(), error) {
	var id string
	if who != nil {
		id = "who " + who.ID
	} else if from, ok := ClientAddr(r); ok { // a stranger, on a public call
		id = from.String()
	} else {
		id, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held[id] >= a.HoldsPerCaller || a.holds >= a.Holds {
		return nil, tooManyWaiting(a.HoldsPerCaller)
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

// heldContext ends with the caller's credential or rights, when the server
// stops, and after d unless that is zero.
func (a *API) heldContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if d > 0 {
		ctx, cancel = withTimeout(ctx, cancel, d)
	}
	off := []func() bool{context.AfterFunc(a.stopCtx, cancel)}
	if who := Caller(ctx); who != nil {
		off = append(off, context.AfterFunc(who.Context, cancel))
	}
	return ctx, func() {
		for _, f := range off {
			f()
		}
		cancel()
	}
}

func withTimeout(ctx context.Context, outer context.CancelFunc, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, d)
	return ctx, func() { cancel(); outer() }
}

// ended says why a held call ended early, nil when it did not.
func (a *API) ended(ctx context.Context) error {
	who := Caller(ctx)
	switch {
	case a.stopCtx.Err() != nil:
		e := Refuse(Stopping, "")
		e.RetryAfter = time.Second
		return e
	case who != nil && who.Context.Err() != nil:
		return Refuse(SignInNeeded, "")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return Refuse(TookTooLong, "")
	}
	return nil
}
