// Package api turns a list of calls into a checked HTTP API, its description
// and the code a web page uses to call it. A call is written once: its
// address, the permission it needs and its handler, whose Go types are the
// request and the answer.
package api

import (
	"cmp"
	"context"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"reflect"
	"regexp"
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
	Grave       bool // a key has it only when it was ticked by name, and never without encryption
	Fresh       bool // a person must have signed in a moment ago
	PeopleOnly  bool // no key can hold it
}

// The two needs that are no permission.
const (
	Public   = "public"    // anybody, no credential is read
	SignedIn = "signed_in" // anybody admitted
)

// Who is an admitted caller.
type Who struct {
	Context context.Context // ends when the credential ends or its rights change; required
	ID      string          // stable per key or person; required
	Name    string
	Holds   []string
}

// Guard answers who sends r, if they hold need now, else a refusal.
type Guard func(r *http.Request, need string) (*Who, error)

// Call is one call of an app's API.
type Call struct {
	Name    string // area.verb, unique: the id in the description and in clients
	Method  string
	Path    string
	Needs   string   // a Permission's name, Public or SignedIn; required
	About   string   // what it does, for people and agents; required
	Codes   []Code   // the refusals of its own
	MayNeed []string // permissions it asks for in addition, depending on what is sent (May)
	Types   []string // media types of a File answer, the usual one first
	Shows   []string // the kinds of Config.Changes whose change makes this answer old
	Status  int      // of the good answer; 200, or 204 without one, when zero
	MaxBody int64    // bytes; Config.MaxBody when zero
	Hold    time.Duration
	Handle  Handler

	in    *input
	out   *schema // of a JSON answer or of a Stream's messages
	kind  string  // answerJSON and so on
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
	return Handler{reflect.TypeFor[In](), reflect.TypeFor[Out](), func(ctx context.Context, in any) (any, error) { return f(ctx, sure[In](in)) }}
}

// Tagged is an answer that can be saved again: its tag goes out as ETag.
type Tagged interface{ Tag() string }

// IfMatch is the tag the caller read. The handler compares it with today's
// and answers Changed when they differ. The caller has it from the ETag of the
// call that reads the same path, or from a field: `from:"revision"`.
type IfMatch string

// Checker is an input that judges itself after it was read and before the
// handler runs: that one of two parts was sent, or that a header names an agent
// the app knows. Embed a struct that has it, and many calls take the same part
// with the same check. Codes are the refusals of Check beside Faulty.
type Checker interface {
	Check(ctx context.Context) error
	Codes() []Code
}

// Config is all an API needs.
type Config struct {
	Title, Version string // Version is main.minor, see Compare
	Permissions    []Permission
	Calls          []Call
	Changes        *Changes // when set, the call changes.watch is added
	// Description is the file Generate wrote, embedded: the running app has no
	// source to read the comments of its types from. When it no longer fits the
	// calls the log says so, and the app describes itself without them.
	Description []byte
	Guard       Guard
	GuardCodes  []Code // the Guard's own refusals, which every call that is not public can answer
	// Update is added to what a client of another version hears: where it gets
	// the right one.
	Update string
	// Translate turns the errors of the app's own packages into refusals, the
	// first that answers one counts. An error nobody knows is an internal one.
	Translate      []func(error) *Error
	FieldCodes     map[string]string // words of the app's own for Faulty, each with what it means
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

	description, reference []byte
	outdated               func() // says so once the calls are served; Generate is what repairs it

	mu    sync.Mutex
	held  map[string]int
	holds int
	past  []*remembered // see Once
}

// mistakes are what is wrong with an app's list of calls.
type mistakes []error

func (e *mistakes) add(format string, args ...any) { *e = append(*e, fmt.Errorf(format, args...)) }

// New checks everything and names every mistake at once.
func New(cfg Config) (*API, error) {
	a := &API{Config: cfg, mux: http.NewServeMux(), held: map[string]int{}, outdated: func() {}}
	a.stopCtx, a.Stop = context.WithCancel(context.Background()) //nolint:gosec // G118: the app calls Stop
	a.MaxBody = cmp.Or(a.MaxBody, 64<<10)
	a.BodyTime = cmp.Or(a.BodyTime, 30*time.Second)
	a.Holds = cmp.Or(a.Holds, 1024)
	a.HoldsPerCaller = cmp.Or(a.HoldsPerCaller, 64)
	a.Log = cmp.Or(a.Log, slog.Default())
	var errs mistakes
	a.FieldCodes = maps.Clone(FieldCodes)
	for word, about := range cfg.FieldCodes {
		if was := a.FieldCodes[word]; about == "" || was != "" && was != about {
			errs.add("field code %q: it needs a text, and a name that means nothing else", word)
		}
		a.FieldCodes[word] = about
	}
	var ok bool
	if a.main, a.minor, ok = parseVersion(cfg.Version); !ok {
		errs.add("version %q is not main.minor", cfg.Version)
	}
	errs = append(errs, a.checkPermissions()...)
	a.Calls = slices.Clone(cfg.Calls)
	if cfg.Changes != nil {
		c, err := cfg.Changes.call(cfg.Version)
		errs = append(errs, err)
		a.Calls = append(a.Calls, c)
	}
	a.Calls = append(a.Calls, a.describing()...)
	errs = slices.Concat(errs, a.addCalls(), a.checkCodes())
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if err := a.describeItself(); err != nil {
		return nil, err
	}
	return a, nil
}

var (
	wildcards     = regexp.MustCompile(`\{[^{}]*\}`)
	plainWildcard = regexp.MustCompile(`^\{[A-Za-z_][A-Za-z0-9_]*\}$`) // what the page code finds too
)

func (a *API) checkPermissions() (errs mistakes) {
	seen := map[string]bool{Public: true, SignedIn: true}
	for _, p := range a.Permissions {
		if seen[p.Name] || p.Name == "" || p.About == "" {
			errs.add("permission %q: it needs a name of its own and an About", p.Name)
		}
		if p.Fresh && !p.Grave && !p.PeopleOnly {
			errs.add("permission %q: what a person must confirm with a fresh sign-in, no key may hold by accident: make it Grave or PeopleOnly", p.Name)
		}
		seen[p.Name] = true
	}
	return errs
}

// checkCodes refuses one name for two different refusals.
func (a *API) checkCodes() (errs mistakes) {
	seen := map[string]Code{}
	for i := range a.Calls {
		c := &a.Calls[i]
		for _, k := range c.codes {
			if was, ok := seen[k.Name]; ok && (was.Status != k.Status || was.About != k.About || !maps.Equal(was.Values, k.Values)) {
				errs.add("call %q: code %q means something else in another call", c.Name, k.Name)
			}
			seen[k.Name] = k
			errs = append(errs, k.check(c.Name)...)
		}
	}
	return errs
}

// check says what k lacks, a code of the call of that name.
func (k *Code) check(call string) (errs mistakes) {
	if k.Name == "" || k.About == "" || k.Status < 400 || k.Status > 599 {
		errs.add("call %q: code %q needs a name, an About and a status from 400 to 599", call, k.Name)
	}
	for v, is := range k.Values {
		if valueTypes[is] == nil {
			errs.add("call %q: code %q: its value %s is a %q, which is none of %v", call, k.Name, v, is, sorted(valueTypes))
		}
	}
	return errs
}

// sorted are the names in all, in one order every time.
func sorted[V any](all map[string]V) []string { return slices.Sorted(maps.Keys(all)) }

// each is what f makes of every entry of list.
func each[T, U any](list []T, f func(T) U) []U {
	out := make([]U, 0, len(list))
	for _, v := range list {
		out = append(out, f(v))
	}
	return out
}

// strong reports a permission nobody uses unencrypted, whatever the Guard says.
func (a *API) strong(permission string) bool {
	return slices.ContainsFunc(a.Permissions, func(p Permission) bool { return p.Name == permission && (p.Grave || p.PeopleOnly) })
}

func (a *API) knows(permission string) bool {
	return slices.ContainsFunc(a.Permissions, func(p Permission) bool { return p.Name == permission })
}

// addCalls adds every call, and says what they have wrong among themselves.
func (a *API) addCalls() (errs mistakes) {
	rd := newReader()
	names, spelled := map[string]bool{}, map[string]string{}
	for i := range a.Calls {
		c := &a.Calls[i]
		if names[c.Name] {
			errs.add("call %q: the name is used twice", c.Name)
		}
		names[c.Name] = true
		same := wildcards.ReplaceAllString(c.Path, "{}")
		if was, ok := spelled[same]; ok && was != c.Path {
			errs.add("call %q: %s is also written %s: use one spelling", c.Name, c.Path, was)
		}
		spelled[same] = c.Path
		if err := a.add(rd, c); err != nil {
			errs.add("call %q: %w", c.Name, err)
		}
	}
	for i := range a.Calls {
		if c := &a.Calls[i]; c.in != nil && c.in.match != nil && c.in.matchFrom == "" && a.taggedAt(c.Path) == "" {
			errs.add("call %q: nobody can know its IfMatch: add a GET at %s that answers a Tagged value, or name the field that holds the tag, such as `from:\"revision\"`", c.Name, c.Path)
		}
	}
	return errs
}

// add checks c, learns its types and makes it reachable.
func (a *API) add(rd *reader, c *Call) (err error) {
	errs := a.checkNeeds(c)
	if c.About == "" || !strings.Contains(c.Name, ".") {
		errs.add("it needs a name area.verb and an About")
	}
	if !slices.Contains([]string{"GET", "POST", "PUT", "DELETE"}, c.Method) || !strings.HasPrefix(c.Path, "/") {
		errs.add("it needs GET, POST, PUT or DELETE and a path from /")
	}
	if c.Handle.run == nil {
		return errors.Join(append(errs, errors.New("it has no handler"))...)
	}
	if c.in, err = rd.input(c.Handle.in); err != nil {
		return errors.Join(append(errs, err)...)
	}
	c.in.findSpecial()
	errs = append(errs, c.in.hidden())
	errs = slices.Concat(errs, c.checkPath(), c.checkAnswer(rd), c.checkSpecial())
	c.codes = a.codesOf(c)
	if err = errors.Join(errs...); err == nil {
		err = a.route(c)
	}
	return err
}

// checkNeeds is about who may use c, and whom it concerns when something
// changes.
func (a *API) checkNeeds(c *Call) (errs mistakes) {
	for _, p := range c.MayNeed {
		if !a.knows(p) || c.Needs == Public {
			errs.add("MayNeed %q: it is not in the app's list, or the call is public", p)
		}
	}
	switch {
	case c.Needs == "":
		errs.add("it names no permission")
	case c.Needs != Public && c.Needs != SignedIn && !a.knows(c.Needs):
		errs.add("permission %q is not in the app's list", c.Needs)
	case c.Needs != Public && a.Guard == nil:
		errs.add("it needs a Guard")
	}
	for _, s := range c.Shows {
		if a.Changes == nil || !slices.ContainsFunc(a.Changes.kinds, func(k *Kind) bool { return k.name == s }) || c.Method != http.MethodGet {
			errs.add("Shows %q: Config.Changes has no such kind, or the call is no GET", s)
		}
	}
	return errs
}

// checkPath compares the parts of the address with the fields that take them.
func (c *Call) checkPath() (errs mistakes) {
	fields := each(c.in.path, func(f *field) string { return "{" + f.name + "}" })
	parts := wildcards.FindAllString(c.Path, -1)
	if slices.ContainsFunc(parts, func(p string) bool { return !plainWildcard.MatchString(p) }) {
		errs.add("a part of %s has a name of other than letters, digits and _", c.Path)
	} else if !sameSet(parts, fields) {
		errs.add("its path %s and its path fields %v differ", c.Path, fields)
	}
	return errs
}

// checkAnswer learns what c answers, and with which status when it is good.
func (c *Call) checkAnswer(rd *reader) (errs mistakes) {
	of := c.Handle.out
	switch c.kind = answerOf(of); c.kind {
	case answerStream:
		of = sure[streamed](reflect.Zero(of).Interface()).message()
		fallthrough
	case answerJSON:
		out, err := rd.of(of)
		c.out, errs = out, append(errs, err)
	}
	if (c.kind == answerFile) != (len(c.Types) > 0) {
		errs.add("Types belong to a File answer, which needs them")
	}
	if c.Method != http.MethodGet && (c.kind == answerStream || c.kind == answerSocket || c.kind == answerRedirect || c.kind == answerForm) {
		errs.add("a %s is a GET", c.kind)
	}
	return append(errs, c.checkStatus())
}

func (c *Call) checkStatus() error {
	if c.Status != 0 && c.kind != answerJSON && c.kind != answerNone {
		return fmt.Errorf("a %s has a status of its own", c.kind)
	}
	usual := map[string]int{answerNone: http.StatusNoContent, answerRedirect: http.StatusSeeOther, answerSocket: http.StatusSwitchingProtocols}
	c.Status = cmp.Or(c.Status, usual[c.kind], http.StatusOK)
	if empty := c.Status == http.StatusNoContent || c.Status == http.StatusResetContent; c.Status > 399 || c.kind == answerJSON && (empty || c.Status > 299) {
		return fmt.Errorf("its good answer cannot have the status %d", c.Status)
	}
	return nil
}

// route makes c reachable. The mux panics when two calls claim one address.
func (a *API) route(c *Call) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("its address: %v", p)
		}
	}()
	a.mux.Handle(c.Method+" "+c.Path, &route{a, c})
	return nil
}

func sameSet(x, y []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(x)), slices.Sorted(slices.Values(y)))
}

// codesOf is every refusal c can answer.
func (a *API) codesOf(c *Call) []Code {
	out := slices.Concat(c.Codes, common)
	add := func(when bool, codes ...Code) {
		if when {
			out = append(out, codes...)
		}
	}
	if k, ok := reflect.TypeAssert[Checker](reflect.New(c.Handle.in)); ok {
		add(true, k.Codes()...)
	}
	add(c.Needs != Public, SignInNeeded)
	add(c.Needs != Public, codeOtherCaller)
	add(c.Needs != Public, a.GuardCodes...)
	add(c.Needs != Public && c.Needs != SignedIn || len(c.MayNeed) > 0, PermissionNeeded, FreshSignInNeeded)
	add(c.Method != http.MethodGet || c.kind == answerSocket, OtherSite)
	add(c.in.body != nil || c.in.upload, codeTooLarge, codeWrongType, codeTooSlow)
	add(c.kind == answerFile, codeWrongRange, Changed)
	add(c.in.page != nil || c.in.after != nil, InvalidNext)
	add(c.in.match != nil, codeTagNeeded, Changed)
	add(c.stays(), codeTooManyWaiting, Stopping)
	add(c.kind == answerSocket, codeUpgradeNeeded)
	add(c.Hold > 0 || c.in.once != nil, codeTookTooLong)
	add(c.in.once != nil, codeRepeatDiffers, codeTooManyRepeatable, codeTooManyWaiting, Stopping)
	slices.SortStableFunc(out, func(x, y Code) int { return x.Status - y.Status })
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(k Code) bool { was := seen[k.Name]; seen[k.Name] = true; return was })
}

// stays reports a call that keeps its connection for longer than an answer.
func (c *Call) stays() bool { return c.Hold > 0 || c.kind == answerStream || c.kind == answerSocket }

func mayAnswer(c *Call, code Code) bool {
	return c == nil || slices.ContainsFunc(c.codes, func(k Code) bool { return k.Name == code.Name })
}

type route struct {
	a *API
	c *Call
}

type guardKey struct{}

// otherGuard is a guard For put in place of a's own, and of nobody else's: a
// handler may call a second API with its context.
type otherGuard struct {
	a *API
	g Guard
}

// For serves the same calls behind another Guard, for a listener whose
// callers are known in another way, such as a socket only the app's own user
// can open. Everything else stays the same.
func (a *API) For(g Guard) http.Handler {
	a.outdated()
	o := &otherGuard{a, g}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.serveHTTP(w, r.WithContext(context.WithValue(r.Context(), guardKey{}, o)))
	})
}

func (rt *route) ServeHTTP(w http.ResponseWriter, r *http.Request) { rt.a.serve(w, r, rt.c) }

// Bare serves the calls with nothing in front: neither the host name nor the
// encryption is checked. Package serve puts both in front; use Bare only in
// tests and behind a front of your own.
func (a *API) Bare() http.Handler {
	a.outdated()
	return http.HandlerFunc(a.serveHTTP)
}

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
func Unencrypted(r *http.Request) bool { return kept[bool](r.Context(), unencryptedKey{}) }

// kept is what ctx carries under key, the zero T when it carries none.
func kept[T any](ctx context.Context, key any) T { v, _ := ctx.Value(key).(T); return v }

type clientKey struct{}

// WithClientAddr tells the calls where r comes from; find runs when somebody
// asks, and gives the zero Addr when it cannot be told.
func WithClientAddr(r *http.Request, find func() netip.Addr) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), clientKey{}, find))
}

// ClientAddr is the address of whoever sent r, seen through the trusted
// proxies. It is false when it cannot be told, such as behind a proxy nobody
// named or a container network that hides its callers: then assume the worst.
func ClientAddr(r *http.Request) (netip.Addr, bool) {
	find, ok := r.Context().Value(clientKey{}).(func() netip.Addr)
	if !ok {
		return netip.Addr{}, false
	}
	a := find()
	return a, a.IsValid()
}

// serveHTTP answers every request in one form, also where no call is.
func (a *API) serveHTTP(w http.ResponseWriter, r *http.Request) {
	outside := r // a log in front reads the pattern from it
	r, id := withID(r)
	r = r.WithContext(context.WithValue(r.Context(), whoKey{}, (*Who)(nil))) // whoever called from outside
	h := w.Header()
	h.Set("X-Request-Id", id)
	h.Set("Api-Version", a.Version)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox") // an answer opened as a page runs nothing
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if v := r.Header.Get("Api-Version"); v != "" && !a.serves(v) {
		e := refuseWith(codeOtherVersion, "server", a.Version)
		e.Message = strings.TrimSpace(codeOtherVersion.About + " " + a.Update)
		if _, _, ok := parseVersion(v); ok { // anything else is not ours to repeat
			e.Detail["needed"] = v
		}
		a.refuse(w, r, nil, e)
		return
	}
	if path.Clean(r.URL.Path) != r.URL.Path {
		a.refuse(w, r, nil, Refuse(codeNotFound, ""))
		return
	}
	next, pattern := a.mux.Handler(r)
	if rt, ok := next.(*route); ok {
		outside.Pattern = pattern
		if r.Method == http.MethodHead && !headed(rt) {
			h.Set("Allow", rt.c.Method)
			a.refuse(w, r, nil, Refuse(WrongMethod, ""))
			return
		}
		a.mux.ServeHTTP(w, r)
		return
	}
	probe := httptest.NewRecorder() // the mux knows which methods the path takes
	next.ServeHTTP(probe, r)
	if allow := probe.Header().Get("Allow"); allow != "" {
		get := r.Clone(r.Context())
		get.Method = http.MethodGet
		if h, _ := a.mux.Handler(get); !headed(h) {
			allow = strings.Replace(allow, ", HEAD", "", 1)
		}
		h.Set("Allow", allow)
		a.refuse(w, r, nil, Refuse(WrongMethod, ""))
		return
	}
	a.refuse(w, r, nil, Refuse(codeNotFound, ""))
}

// refuse answers before the body was read.
func (a *API) refuse(w http.ResponseWriter, r *http.Request, c *Call, err error) {
	HangUp(w, r)
	a.fail(w, r, c, err)
}

// HangUp ends the connection after an answer that leaves a body unread, for
// whatever refuses in front of the calls. net/http would first wait for up to
// 256 KB of it, before the answer and again after it, however slowly it comes.
func HangUp(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 && r.ProtoMajor == 1 {
		w.Header().Set("Connection", "close")
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Second))
	}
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

// headed reports a call that can be asked for its headers alone. Any other
// would use up a code or start a stream.
func headed(h http.Handler) bool {
	rt, ok := h.(*route)
	return ok && (rt.c.kind == answerJSON || rt.c.kind == answerFile)
}

// callerHeader says in an answer whose it is, and in a request for whom it is
// meant: a page that was opened by one person must not write as another who
// signed in beside it.
const callerHeader = "Api-Caller"

type whoKey struct{}

// Caller is who the call runs for; nil on a public call.
func Caller(ctx context.Context) *Who { return kept[*Who](ctx, whoKey{}) }

// otherSite reports a write that another site's page sends. A write from a
// browser must come from the app's own page, whatever it carries and also on a
// public call: a sign-in carries no cookie and sets one. A program sends
// neither Origin nor Sec-Fetch-Site and passes, unless it carries a cookie:
// then it is a browser too old to say where it comes from.
func (a *API) otherSite(r *http.Request, c *Call) bool {
	if c.kind == answerSocket { // a GET, but it lets the caller write
		r = r.Clone(r.Context())
		r.Method = http.MethodPost
	}
	if a.site.Check(r) != nil {
		return true
	}
	mute := r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "" && r.Header.Get("Cookie") != ""
	return mute && r.Method != http.MethodGet && r.Method != http.MethodHead
}

// admit answers who sends r, if they may use c. Then the context knows them.
func (a *API) admit(r *http.Request, c *Call) (context.Context, error) {
	ctx := r.Context()
	if a.otherSite(r, c) {
		return ctx, Refuse(OtherSite, "")
	}
	if c.Needs == Public {
		if Unencrypted(r) { // it came in for its key, and here nobody would look at the key
			return ctx, Refuse(EncryptionNeeded, "")
		}
		return ctx, nil
	}
	if Unencrypted(r) && a.strong(c.Needs) {
		return ctx, Refuse(EncryptionNeeded, "")
	}
	who, err := a.guard(ctx)(bodiless(ctx, r), c.Needs)
	if err != nil {
		return ctx, err
	}
	if who == nil || who.ID == "" || who.Context == nil {
		return ctx, errors.New("the Guard answered no refusal, but no ID or no Context either, so nothing would end with the credential")
	}
	if _, err := quoted(who.ID); err != nil {
		return ctx, errors.New("the Guard answered an ID no header can carry")
	}
	if meant := r.Header.Values(callerHeader); len(meant) > 1 || len(meant) == 1 && meant[0] != who.ID {
		return ctx, Refuse(codeOtherCaller, "") // somebody else signed in while the page was open
	}
	return context.WithValue(ctx, whoKey{}, who), nil
}

// bodiless is r for those who say who sent it: nothing of the body is touched
// before that is known.
func bodiless(ctx context.Context, r *http.Request) *http.Request {
	r = r.WithContext(ctx)
	r.Body, r.ContentLength = http.NoBody, 0
	return r
}

func (a *API) guard(ctx context.Context) Guard {
	if o := a.other(ctx); o != nil {
		return o.g
	}
	return a.Guard
}

func (a *API) other(ctx context.Context) *otherGuard {
	if o := kept[*otherGuard](ctx, guardKey{}); o != nil && o.a == a {
		return o
	}
	return nil
}

// exchange is one request on its way through a call.
type exchange struct {
	api  *API
	call *Call
	w    *begun
	r    *http.Request // its context is ctx
	ctx  context.Context
	came context.Context // ends when the caller leaves
	up   *upload
	set  []*http.Cookie
	body []byte // as it came, for Once

	granted []string // what May allowed
}

// begun is a writer that knows whether the answer has begun: then it can only
// be broken off, never replaced.
type begun struct {
	http.ResponseWriter
	yes bool
}

func (b *begun) Unwrap() http.ResponseWriter { return b.ResponseWriter }
func (b *begun) WriteHeader(status int)      { b.yes = true; b.ResponseWriter.WriteHeader(status) }
func (b *begun) Write(p []byte) (int, error) { b.yes = true; return b.ResponseWriter.Write(p) }
func (b *begun) FlushError() error {
	b.yes = true
	return http.NewResponseController(b.ResponseWriter).Flush()
}

type exchangeKey struct{}

func exchangeOf(ctx context.Context) *exchange { return kept[*exchange](ctx, exchangeKey{}) }

// Request is the request a handler runs for, without its body and its key,
// for a library that needs its cookies, its address or its headers. It is nil
// outside a call.
func Request(ctx context.Context) *http.Request {
	x := exchangeOf(ctx)
	if x == nil {
		return nil
	}
	r := x.r.Clone(ctx)
	r.Body, r.ContentLength = http.NoBody, 0
	r.Header.Del("Authorization")
	return r
}

// SetCookie sends cookie with the handler's good answer. With a refusal only a
// cookie that is taken back goes out (a MaxAge under zero), so that a sign-in
// that fails after all signs nobody in. Call it before the handler returns.
func SetCookie(ctx context.Context, cookie *http.Cookie) error {
	x := exchangeOf(ctx)
	if x == nil {
		return errors.New("SetCookie outside a call")
	}
	if x.call.in.once != nil {
		return errors.New("SetCookie in a call with Once: a repeat would answer without the cookie")
	}
	if err := cookie.Valid(); err != nil {
		return err
	}
	x.set = append(x.set, cookie)
	return nil
}

// cookies puts what the handler set on the answer.
func (x *exchange) cookies(good bool) {
	for _, c := range x.set {
		if good || c.MaxAge < 0 {
			x.w.Header().Add("Set-Cookie", c.String())
		}
	}
	x.set = nil
}

// May asks the Guard again, for a permission a call needs only for some of
// what it is sent. The call names it in MayNeed. The answer is nil or the
// refusal to return.
func May(ctx context.Context, permission string) error {
	_, err := may(ctx, permission)
	return err
}

func may(ctx context.Context, permission string) (*Who, error) {
	x := exchangeOf(ctx)
	if x == nil || !slices.Contains(x.call.MayNeed, permission) {
		return nil, fmt.Errorf("the call does not name %q in MayNeed", permission)
	}
	if Unencrypted(x.r) && x.api.strong(permission) {
		return nil, Refuse(EncryptionNeeded, "")
	}
	who, err := x.api.guard(ctx)(bodiless(ctx, x.r), permission)
	if err == nil {
		x.granted = append(x.granted, permission)
	}
	return who, err
}

// serve runs one call: who, then room for them, then read, then do. Nothing of
// the body is touched before the caller is known.
func (a *API) serve(out http.ResponseWriter, r *http.Request, c *Call) {
	x := &exchange{api: a, call: c, w: &begun{ResponseWriter: out}, came: r.Context(), r: r}
	defer x.rescue()

	ctx, err := a.admit(r, c) // who it is, and that they may
	x.goOn(ctx)
	if err != nil {
		x.refuse(err)
		return
	}
	if who := Caller(ctx); who != nil {
		x.w.Header().Set(callerHeader, who.ID)
	}
	if c.kind == answerSocket && !upgrades(r) {
		x.w.Header().Set("Upgrade", "websocket")
		x.refuse(Refuse(codeUpgradeNeeded, ""))
		return
	}

	if c.stays() { // it takes a place, of which a caller has only so many
		free, full := a.hold(Caller(ctx), r)
		if full != nil {
			x.refuse(full)
			return
		}
		defer free()
	}
	if c.stays() || c.kind == answerFile || c.in.upload { // it lasts, and must not outlive the credential
		var end context.CancelFunc
		ctx, end = a.heldContext(ctx, c.Hold)
		defer end()
	}
	x.goOn(context.WithValue(ctx, exchangeKey{}, x))

	in, err := a.read(x) // only now the body
	if err != nil {
		x.refuse(err)
		return
	}
	if c.in.once != nil && in.FieldByIndex(c.in.once).String() != "" { // the caller may repeat it
		x.finish(a.once(x, in))
		return
	}
	if err = judge(x.ctx, in); err != nil {
		x.finish(good{}, x.verdict(err))
		return
	}
	answer, err := c.Handle.run(x.ctx, in.Interface())
	x.send(in, answer, x.verdict(err))
}

// judge lets the input judge itself.
func judge(ctx context.Context, in reflect.Value) error {
	if k, ok := reflect.TypeAssert[Checker](in.Addr()); ok {
		return k.Check(ctx)
	}
	return nil
}

// goOn continues x under ctx.
func (x *exchange) goOn(ctx context.Context) { x.ctx, x.r = ctx, x.r.WithContext(ctx) }

func (x *exchange) refuse(err error) { x.api.refuse(x.w, x.r, x.call, err) }

// rescue answers for a handler that panics.
func (x *exchange) rescue() {
	p := recover()
	if p == nil {
		return
	}
	if p == http.ErrAbortHandler {
		panic(p)
	}
	err := fmt.Errorf("panic of type %T at %s", p, place())
	if x.w.yes { // half an answer must not look whole
		x.api.Log.ErrorContext(x.r.Context(), "call broke off", "call", x.call.Name, "request_id", requestID(x.r.Context()), "error", err)
		panic(http.ErrAbortHandler)
	}
	x.w.Header().Del("Set-Cookie")
	x.cookies(false)
	x.refuse(err)
}

// upgrades reports a request that a two-way connection can grow out of.
func upgrades(r *http.Request) bool {
	return r.ProtoMajor == 1 && strings.Contains(strings.ToLower(strings.Join(r.Header.Values("Connection"), ",")), "upgrade")
}

// verdict is what the handler said, or what it cannot know: that the body was
// not whole, or that the caller lost the right to an answer meanwhile.
func (x *exchange) verdict(err error) error {
	if x.up != nil {
		HangUp(x.w, x.r)        // whatever the handler left unread
		if x.up.failed != nil { // also when the handler overlooked it
			err = x.up.failed
		}
	}
	who := Caller(x.ctx)
	switch {
	case !x.call.stays() && x.call.kind != answerFile: // too short for anything to end meanwhile
	case err != nil: // a good answer stands, whatever ended meanwhile
		err = cmp.Or(x.api.ended(x.ctx), err)
	case x.call.Method == http.MethodGet && who != nil && who.Context.Err() != nil: // but what was read is no longer theirs
		err = Refuse(SignInNeeded, "")
	}
	return err
}

// send answers what the handler gave for in, or err.
func (x *exchange) send(in reflect.Value, answer any, err error) {
	var g good
	if err == nil {
		x.cookies(true)
		if s, ok := answer.(special); !ok {
			g, err = encode(x.call, in, answer)
		} else if err = s.answer(x); err == nil {
			return // it has written itself
		}
	}
	if f, ok := answer.(File); ok { // nobody gets it any more
		f.shut()
	}
	x.finish(g, err)
}

// finish answers g, or err to a caller that is still there.
func (x *exchange) finish(g good, err error) {
	switch {
	case err == nil:
		g.write(x.w)
	case x.came.Err() != nil:
		x.api.Log.InfoContext(x.ctx, "the caller left", "call", x.call.Name, "request_id", requestID(x.ctx))
	default:
		x.w.Header().Del("Set-Cookie")
		x.cookies(false)
		x.api.fail(x.w, x.r, x.call, err)
	}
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
	var err error
	if t, ok := out.(Tagged); ok {
		if g.tag, err = quoted(t.Tag()); err != nil {
			return g, err
		}
	}
	if c.kind == answerNone {
		return g, nil
	}
	if c.in.page != nil {
		v := reflect.ValueOf(out)
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return g, errors.New("a list call answered no list")
			}
			v = v.Elem()
		}
		p := reflect.New(v.Type()) // the List may sit inside an answer of the app's own
		p.Elem().Set(v)
		if l, ok := reflect.TypeAssert[pageAnswer](p); ok {
			if wrong := l.finish(sure[Page](in.FieldByIndex(c.in.page).Interface())); wrong != nil {
				return g, wrong
			}
			out = p.Interface()
		}
	}
	// An empty list goes out as [], an empty map as {}, as the description says.
	g.body, err = json.Marshal(out, forWire)
	return g, err
}

// forWire writes an answer: names in a fixed order, and omitempty as every Go
// programmer knows it, which leaves out 0 and false too.
var forWire = json.JoinOptions(json.Deterministic(true), jsontext.EscapeForJS(true), jsonv1.OmitEmptyWithLegacySemantics(true))

// quoted is tag as a header carries it. A tag nobody could send back would
// make every save fail without a word, so it fails here.
func quoted(tag string) (string, error) {
	for _, c := range []byte(tag) {
		if c <= ' ' || c == '"' || c >= 0x7f {
			tag = ""
		}
	}
	if tag == "" {
		return "", errors.New("the answer's tag is empty or holds a blank, a quote or a letter outside ASCII")
	}
	return `"` + tag + `"`, nil
}
