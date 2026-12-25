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
	"runtime"
	"slices"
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
	// Send it to get the next page; null on the last one.
	//
	// The handler puts the position after its last item here.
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
	// the sources not in missing_sources is newer.
	AsOf *time.Time `json:"as_of,omitempty"`
	// The sources that could not be read since: something may be missing, and
	// an empty list does not mean that there is nothing.
	Missing []string `json:"missing_sources,omitempty"`
}

// Many says what became of many entries.
//
// It is the answer of Each.
type Many[ID comparable] struct {
	// How many were done. One that already was as asked counts.
	Done int `json:"done"`
	// The entries that were not done, each with why.
	Refused []Refused[ID] `json:"refused"`
}

// Refused is one entry that was not done, in the words the call would have
// used for it alone.
type Refused[ID comparable] struct {
	ID ID `json:"id"`
	// One of the codes of this call. It decides; the message is for people.
	Code    string `json:"code"`
	Message string `json:"message"`
	// The values the code names.
	Detail map[string]any `json:"detail,omitempty"`
}

// Each does one thing to every id, one after another, and to one that is
// named twice once. What f refuses with a code of the call stands in the
// answer, and the rest goes on. Any other error ends it and is the error of
// the whole call: take back what was done, or the caller has to read what
// became of it. Bound the ids in the input with `max`.
func Each[ID comparable](ctx context.Context, ids []ID, f func(context.Context, ID) error) (Many[ID], error) {
	x, seen, out := exchangeOf(ctx), make(map[ID]bool, len(ids)), Many[ID]{Refused: []Refused[ID]{}}
	if x == nil {
		return out, errors.New("Each outside a call")
	}
	told := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if ctx.Err() != nil {
			return out, context.Cause(ctx)
		}
		err := f(ctx, id)
		if err == nil {
			out.Done++
			continue
		}
		e := x.api.refusalOf(x.call, err)
		if e == nil || e.Code.Name == Internal.Name {
			return out, err
		}
		if !told[e.Code.Name] { // one line for each kind of refusal, not for each entry
			told[e.Code.Name] = true
			x.api.logRefusal(x.r, x.call, e)
		}
		out.Refused = append(out.Refused, Refused[ID]{id, e.Code.Name, e.Message, e.Detail})
	}
	return out, nil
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

// begin finds the start of the page in what the caller sent.
func (p *Page) begin(question string) error {
	p.Limit, p.question = cmp.Or(p.Limit, 50), question
	if p.Next == "" {
		return nil
	}
	asked, pos, ok := strings.Cut(p.Next, ".")
	if !ok || asked != question || pos == "" {
		return Refuse(InvalidNext, "")
	}
	p.Position = pos
	return nil
}

// question is a short mark of what was asked: the call, its address and its
// filters. It keeps a next from being used for another question. It is no
// secret and gives no right.
func question(c *Call, r *http.Request) string {
	q := r.URL.Query()
	q.Del("next")
	q.Del("limit")
	asked := append([]string{c.Name, r.URL.EscapedPath(), q.Encode()}, c.in.headersOf(r)...)
	sum := sha256.Sum256([]byte(strings.Join(asked, "\n")))
	return hex.EncodeToString(sum[:6])
}

// headersOf is what r says in the headers of in.
func (in *input) headersOf(r *http.Request) []string {
	return each(in.header, func(f *field) string { return r.Header.Get(f.name) })
}

// findSpecial finds the parts of In that change how the call runs.
func (in *input) findSpecial() {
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
}

var specials = []reflect.Type{reflect.TypeFor[Page](), reflect.TypeFor[IfMatch](), reflect.TypeFor[After](), reflect.TypeFor[Once](), reflect.TypeFor[AnyQuery]()}

// hidden refuses an input of which a part would be left out in silence: when
// two embedded structs both bring one, Go shows neither.
func (in *input) hidden() error {
	return (&search{in: in.typ, found: map[reflect.Type]bool{}}).walk(in.typ)
}

// search goes through all that an input is made of.
type search struct {
	in    reflect.Type
	found map[reflect.Type]bool
}

func (s *search) walk(t reflect.Type) error {
	judges := 0
	for f := range t.Fields() {
		judge, err := s.look(f)
		if err != nil {
			return err
		}
		if judge {
			judges++
		}
	}
	if judges > 1 && !ownCheck(t) {
		return fmt.Errorf("%s embeds %d structs with a Check, and only one or none would run: give it a Check that calls them all", t, judges)
	}
	return nil
}

// look reports whether f is an embedded struct that judges itself.
func (s *search) look(f reflect.StructField) (judge bool, err error) {
	switch {
	case slices.Contains(specials, f.Type):
		return false, s.onlyPlace(f)
	case f.Anonymous && f.Type.Kind() == reflect.Struct:
		return reflect.PointerTo(f.Type).Implements(reflect.TypeFor[Checker]()), s.walk(f.Type)
	}
	return false, nil
}

// onlyPlace refuses a second part of one type, and a tag that would give it a
// second place in the request.
func (s *search) onlyPlace(f reflect.StructField) error {
	if s.found[f.Type] {
		return fmt.Errorf("%s holds %s twice", s.in, f.Type)
	}
	s.found[f.Type] = true
	if f.Tag.Get("query")+f.Tag.Get("path")+f.Tag.Get("header") != "" {
		return fmt.Errorf("%s: %s has its place in the request already, so %s takes no tag for one", s.in, f.Type, f.Name)
	}
	return nil
}

// ownCheck reports that t declares Check itself and has not only got one from
// a struct it embeds, for which Go generates the code.
func ownCheck(t reflect.Type) bool {
	for _, t := range []reflect.Type{t, reflect.PointerTo(t)} {
		if m, ok := t.MethodByName("Check"); ok {
			if file, _ := runtime.FuncForPC(m.Func.Pointer()).FileLine(m.Func.Pointer()); file != "<autogenerated>" {
				return true
			}
		}
	}
	return false
}

// checkSpecial refuses such a part in a call it does not fit.
func (c *Call) checkSpecial() (errs mistakes) { //nolint:gocyclo // four rules side by side, one line each
	in, read := c.in, c.Method == http.MethodGet
	if in.page != nil && !read || read && (in.match != nil || in.body != nil || in.upload) {
		errs.add("a list is a GET; a Body or IfMatch needs a write")
	}
	if in.once != nil && (read || c.Needs == Public || c.kind != answerJSON && c.kind != answerNone || in.upload) {
		errs.add("Once belongs to a write by somebody signed in, with JSON or nothing both ways")
	}
	if in.any != nil && c.kind != answerRedirect && c.kind != answerForm {
		errs.add("AnyQuery belongs to a call that answers a Redirect or a Form")
	}
	if in.after != nil && c.kind != answerStream {
		errs.add("After belongs to a Stream")
	}
	return errs
}

// tagOf says where the tag comes from that c wants in If-Match.
func (a *API) tagOf(c *Call) string {
	if by := a.taggedAt(c.Path); by != "" {
		return "ETag header of the answer to " + by + ", as it came."
	}
	return c.in.matchFrom + " of what you last read, in double quotes."
}

// fill sets the special parts of In.
func (a *API) fill(r *http.Request, c *Call, in reflect.Value) error {
	if c.in.page != nil {
		p := sure[*Page](in.FieldByIndex(c.in.page).Addr().Interface())
		if err := p.begin(question(c, r)); err != nil {
			return err
		}
	}
	if c.in.match != nil {
		// A proxy that compresses turns "3" into W/"3"; it is the same record.
		tag, ok := strings.CutPrefix(strings.TrimPrefix(r.Header.Get("If-Match"), "W/"), `"`)
		tag, end := strings.CutSuffix(tag, `"`)
		if !ok || !end || tag == "" || strings.Contains(tag, `"`) || len(r.Header.Values("If-Match")) != 1 {
			return Refuse(codeTagNeeded, "Send as If-Match the "+a.tagOf(c))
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
			return Faulty("query.after", "repeated")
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
	e := refuseWith(codeTooManyWaiting, "max", most)
	e.RetryAfter = time.Second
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
		a.held[id]--
		if a.held[id] == 0 {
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
	ends := []context.Context{a.stopCtx}
	if who := Caller(ctx); who != nil {
		ends = append(ends, who.Context)
	}
	off := endWith(cancel, ends)
	return ctx, func() { off(); cancel() }
}

// endWith calls end as soon as one of those is over, until off is called.
func endWith(end func(), those []context.Context) (off func()) {
	stops := each(those, func(ctx context.Context) func() bool { return context.AfterFunc(ctx, end) })
	return func() {
		for _, stop := range stops {
			stop()
		}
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
		return Refuse(codeTookTooLong, "")
	}
	return nil
}
