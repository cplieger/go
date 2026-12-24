// Package api turns a list of calls into a checked HTTP API, its description
// and the code a web page uses to call it. A call is written once: its
// address, the permission it needs and its handler, whose Go types are the
// request and the answer.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Permission is one right people and keys can hold.
type Permission struct {
	Name, About string
	Grave       bool // a person needs a fresh sign-in, a key must have it ticked by name
	PeopleOnly  bool // no key can hold it
}

// The two needs that are no permission.
const (
	Public   = "public"    // anybody, no credential is read
	SignedIn = "signed_in" // anybody admitted
)

// Who is an admitted caller.
type Who struct {
	Context context.Context // ends when the credential ends or its rights change
	ID      string          // stable per key or person
	Name    string
	Holds   []string
	Actor   any // who acts, when an app's Actor function says so
}

// Guard answers who sends r, if they hold need now, else a refusal.
type Guard func(r *http.Request, need string) (*Who, error)

// Call is one call of an app's API.
type Call struct {
	Name    string // area.verb, unique: the id in the description and in clients
	Method  string
	Path    string
	Needs   string // a Permission's name, Public or SignedIn; required
	About   string // what it does, for people and agents; required
	Codes   []Code // the refusals of its own
	Status  int    // of the good answer; 200, or 204 without one, when zero
	MaxBody int64  // bytes; Config.MaxBody when zero
	Hold    time.Duration
	Handle  Handler

	in    *input
	out   *schema
	codes []Code
}

// Handler is a handler with its types; only Do makes one.
type Handler struct {
	in, out reflect.Type
	run     func(context.Context, any) (any, error)
}

// None is the answer of a call that has none.
type None struct{}

// Do takes a handler. In's fields say where each part comes from: path, query
// and header tags, and a field named Body. An embedded Page makes the call a
// list, an IfMatch a save that is refused when somebody else saved first.
func Do[In, Out any](f func(context.Context, In) (Out, error)) Handler {
	return Handler{reflect.TypeFor[In](), reflect.TypeFor[Out](), func(ctx context.Context, in any) (any, error) { return f(ctx, in.(In)) }}
}

// Tagged is an answer that can be saved again: its tag goes out as ETag.
type Tagged interface{ Tag() string }

// IfMatch is the tag the caller read. The handler compares it with today's
// and answers Changed when they differ.
type IfMatch string

// Config is all an API needs.
type Config struct {
	Title, Version string // Version is main.minor, see Compare
	Permissions    []Permission
	Calls          []Call
	Guard          Guard
	// Actor, when set, runs after the Guard admitted who. It may read the
	// app's own headers and says who acts, or refuses. It gives no right.
	Actor          func(r *http.Request, who Who) (any, error)
	Log            *slog.Logger
	MaxBody        int64         // 64 KiB when zero
	BodyTime       time.Duration // to send a body; 30 s when zero
	Holds          int           // open held calls in all; 1024 when zero
	HoldsPerCaller int           // open held calls of one caller; 64 when zero
}

// API serves the calls.
type API struct {
	Config
	mux     *http.ServeMux
	site    http.CrossOriginProtection
	stopCtx context.Context
	Stop    context.CancelFunc // ends every held call
	main    int
	minor   int

	mu    sync.Mutex
	held  map[string]int
	holds int
}

func orElse[T comparable](v *T, other T) {
	var zero T
	if *v == zero {
		*v = other
	}
}

// New checks everything and names every mistake at once.
func New(cfg Config) (*API, error) {
	a := &API{Config: cfg, mux: http.NewServeMux(), held: map[string]int{}}
	a.stopCtx, a.Stop = context.WithCancel(context.Background())
	orElse(&a.MaxBody, 64<<10)
	orElse(&a.BodyTime, 30*time.Second)
	orElse(&a.Holds, 1024)
	orElse(&a.HoldsPerCaller, 64)
	orElse(&a.Log, slog.Default())
	var errs []error
	var ok bool
	if a.main, a.minor, ok = parseVersion(cfg.Version); !ok {
		errs = append(errs, fmt.Errorf("version %q is not main.minor", cfg.Version))
	}
	rd := &reader{seen: map[reflect.Type]*schema{}}
	names := map[string]bool{}
	a.Calls = slices.Clone(cfg.Calls)
	for i := range a.Calls {
		c := &a.Calls[i]
		if names[c.Name] {
			errs = append(errs, fmt.Errorf("call %q: the name is used twice", c.Name))
		}
		names[c.Name] = true
		if err := a.add(rd, c); err != nil {
			errs = append(errs, fmt.Errorf("call %q: %w", c.Name, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *API) add(rd *reader, c *Call) (err error) {
	var errs []error
	known := slices.ContainsFunc(a.Permissions, func(p Permission) bool { return p.Name == c.Needs })
	switch {
	case c.Needs == "":
		errs = append(errs, errors.New("it names no permission"))
	case !known && c.Needs != Public && c.Needs != SignedIn:
		errs = append(errs, fmt.Errorf("permission %q is not in the app's list", c.Needs))
	case c.Needs != Public && a.Guard == nil:
		errs = append(errs, errors.New("it needs a Guard"))
	}
	if c.About == "" || !strings.Contains(c.Name, ".") {
		errs = append(errs, errors.New("it needs a name area.verb and an About"))
	}
	if !slices.Contains([]string{"GET", "POST", "PUT", "DELETE"}, c.Method) || !strings.HasPrefix(c.Path, "/") {
		errs = append(errs, errors.New("it needs GET, POST, PUT or DELETE and a path from /"))
	}
	if c.Handle.run == nil {
		return errors.Join(append(errs, errors.New("it has no handler"))...)
	}
	if c.in, err = rd.input(c.Handle.in); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if c.Handle.out != reflect.TypeFor[None]() {
		if c.out, err = rd.of(c.Handle.out); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Status == 0 {
		c.Status = http.StatusOK
		if c.out == nil {
			c.Status = http.StatusNoContent
		}
	}
	errs = append(errs, c.in.special(c)...)
	c.codes = codesOf(c)
	if len(errs) == 0 {
		a.mux.Handle(c.Method+" "+c.Path, &route{a, c})
	}
	return errors.Join(errs...)
}

// codesOf is every refusal c can answer.
func codesOf(c *Call) []Code {
	out := slices.Clone(c.Codes)
	add := func(when bool, codes ...Code) {
		if when {
			out = append(out, codes...)
		}
	}
	add(true, Internal, NotFound, OtherVersion, InvalidRequest)
	add(c.Needs != Public, SignInNeeded, KeyInClear)
	add(c.Needs != Public && c.Needs != SignedIn, PermissionNeeded, FreshSignInNeeded)
	add(c.Method != http.MethodGet, OtherSite)
	add(c.in.body != nil, TooLarge, WrongType, TooSlow)
	add(c.in.page != nil, InvalidNext)
	add(c.in.match != nil, TagNeeded, Changed)
	add(c.Hold > 0, TooManyWaiting, Stopping)
	slices.SortStableFunc(out, func(x, y Code) int { return x.Status - y.Status })
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(k Code) bool { was := seen[k.Name]; seen[k.Name] = true; return was })
}

func (a *API) mayAnswer(c *Call, code Code) bool {
	return c == nil || slices.ContainsFunc(c.codes, func(k Code) bool { return k.Name == code.Name })
}

type route struct {
	a *API
	c *Call
}

type guardKey struct{}

// For serves the same calls behind another Guard, for a listener whose
// callers are known in another way, such as a socket only the app's own user
// can open. Everything else stays the same.
func (a *API) For(g Guard) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.serveHTTP(w, r.WithContext(context.WithValue(r.Context(), guardKey{}, g)))
	})
}

func (rt *route) ServeHTTP(w http.ResponseWriter, r *http.Request) { rt.a.serve(w, r, rt.c) }

// Bare serves the calls with nothing in front: neither the host name nor the
// encryption is checked. Package serve puts both in front; use Bare only in
// tests and behind a front of your own.
func (a *API) Bare() http.Handler { return http.HandlerFunc(a.serveHTTP) }

// Refuse answers e in the one form, for whatever stands in front of the calls.
func (a *API) Refuse(w http.ResponseWriter, r *http.Request, e *Error) {
	r, id := withID(r)
	w.Header().Set("X-Request-Id", id)
	w.Header().Set("Api-Version", a.Version)
	w.Header().Set("Cache-Control", "no-store")
	a.refuse(w, r, nil, e)
}

type unencryptedKey struct{}

// WithUnencrypted marks a request that came over plain HTTP from the home
// network, for the Guard.
func WithUnencrypted(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), unencryptedKey{}, true))
}

// Unencrypted reports that whoever listens on the home network could read r,
// its key included. A Guard refuses a powerful key then.
func Unencrypted(r *http.Request) bool {
	v, _ := r.Context().Value(unencryptedKey{}).(bool)
	return v
}

// serveHTTP answers every request in one form, also where no call is.
func (a *API) serveHTTP(w http.ResponseWriter, r *http.Request) {
	r, id := withID(r)
	h := w.Header()
	h.Set("X-Request-Id", id)
	h.Set("Api-Version", a.Version)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if v := r.Header.Get("Api-Version"); v != "" && !a.serves(v) {
		e := Refuse(OtherVersion, "")
		e.Detail = map[string]any{"server": a.Version, "needed": v}
		a.refuse(w, r, nil, e)
		return
	}
	next, pattern := a.mux.Handler(r)
	if pattern != "" {
		a.mux.ServeHTTP(w, r)
		return
	}
	probe := httptest.NewRecorder() // the mux knows which methods the path takes
	next.ServeHTTP(probe, r)
	if allow := probe.Header().Get("Allow"); allow != "" {
		h.Set("Allow", allow)
		a.refuse(w, r, nil, Refuse(WrongMethod, ""))
		return
	}
	a.refuse(w, r, nil, Refuse(NotFound, ""))
}

// refuse answers before the body was read. net/http waits for up to 256 KB
// of an unread body before it sends an answer on a connection it keeps, so a
// refused caller could hold it; closing sends the answer at once.
func (a *API) refuse(w http.ResponseWriter, r *http.Request, c *Call, err error) {
	if r.ContentLength != 0 {
		w.Header().Set("Connection", "close")
	}
	a.fail(w, r, c, err)
}

func parseVersion(v string) (mainPart, minor int, ok bool) {
	x, y, ok := strings.Cut(v, ".")
	mainPart, err1 := strconv.Atoi(x)
	minor, err2 := strconv.Atoi(y)
	return mainPart, minor, ok && err1 == nil && err2 == nil && mainPart >= 0 && minor >= 0
}

// serves reports whether a client that needs version v finds here what it
// needs: the same main number, and nothing newer than this.
func (a *API) serves(v string) bool {
	mainPart, minor, ok := parseVersion(v)
	return ok && mainPart == a.main && minor <= a.minor
}

type whoKey struct{}

// Caller is who the call runs for; nil on a public call.
func Caller(ctx context.Context) *Who { w, _ := ctx.Value(whoKey{}).(*Who); return w }

// admit answers who sends r. A write from a browser must come from the app's
// own page, whatever it carries and also on a public call: a sign-in carries
// no cookie and sets one. A program sends neither Origin nor Sec-Fetch-Site
// and passes.
func (a *API) admit(r *http.Request, c *Call) (context.Context, error) {
	ctx := r.Context()
	if a.site.Check(r) != nil {
		return ctx, Refuse(OtherSite, "")
	}
	if c.Needs == Public {
		return ctx, nil
	}
	guard := a.Guard
	if g, ok := ctx.Value(guardKey{}).(Guard); ok {
		guard = g
	}
	who, err := guard(r, c.Needs)
	if err != nil {
		return ctx, err
	}
	if who == nil {
		return ctx, errors.New("the Guard answered nobody and no refusal")
	}
	if a.Actor != nil {
		named := *who // what the Actor function gets changes no right
		named.Holds = slices.Clone(who.Holds)
		actor, err := a.Actor(r, named)
		if err != nil {
			return ctx, err
		}
		named = *who
		named.Actor = actor
		who = &named
	}
	return context.WithValue(ctx, whoKey{}, who), nil
}

// serve runs one call: who, then read, then do. Nothing of the body is
// touched before the caller is known.
func (a *API) serve(w http.ResponseWriter, r *http.Request, c *Call) {
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			a.refuse(w, r, c, fmt.Errorf("panic of type %T at %s", p, place()))
		}
	}()
	ctx, err := a.admit(r, c)
	if err != nil {
		a.refuse(w, r, c, err)
		return
	}
	if c.Hold > 0 {
		done, err := a.hold(Caller(ctx))
		if err != nil {
			a.refuse(w, r, c, err)
			return
		}
		defer done()
		var end context.CancelFunc
		ctx, end = a.heldContext(ctx, c.Hold)
		defer end()
	}
	in, err := a.read(w, r, c)
	if err == nil {
		err = fill(r, c, in)
	}
	if err != nil {
		a.refuse(w, r, c, err)
		return
	}
	out, err := c.Handle.run(ctx, in.Interface())
	if c.Hold > 0 {
		if why := a.ended(ctx); why != nil {
			err = why
		}
	}
	var g good
	if err == nil {
		g, err = encode(c, in, out)
	}
	if err != nil {
		a.fail(w, r, c, err)
		return
	}
	g.write(w)
}

// place names the first line of the app's own code on the way to a panic.
func place() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "runtime.") || !more {
			return fmt.Sprintf("%s:%d", f.File, f.Line)
		}
	}
}

func encode(c *Call, in reflect.Value, out any) (good, error) {
	g := good{status: c.Status}
	if t, ok := out.(Tagged); ok {
		g.tag = strconv.Quote(t.Tag())
	}
	if c.out == nil {
		return g, nil
	}
	if l, ok := out.(pageAnswer); ok && c.in.page != nil {
		out = l.page(in.FieldByIndex(c.in.page).Interface().(Page).question)
	}
	var err error
	g.body, err = json.Marshal(out)
	return g, err
}
