package httpwire

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The rows Derive makes for a table's live lists (Table.Lists).
const (
	listsArea = "lists"
	listsLive = listsArea + ".live"
	listsNow  = listsArea + ".now"
)

const (
	listsBeat   = 15 * time.Second       // a line says at least so often where the lists are
	listsGather = 100 * time.Millisecond // a line looks at most so often, so what moves within it goes into one word
	listsRetry  = time.Second            // until a guard that could not say is asked again
	listsWrite  = 10 * time.Second       // how long one word may take to go out
	listsAsk    = 5 * time.Second        // how long the guard may take to say who may hear
	maxLists    = 64                     // the lists one line tells of
)

// ListGuard is the optional part of a Guard that says who may hear that a list
// has moved. New requires it on a table with Lists, where a read that names
// Changes is not Public.
type ListGuard interface {
	// MayRead says, for each of reads, whether p could make it at this moment:
	// its class, scopes, recent sign-in and PersonOnly. p is who opened the
	// line. It is asked again every 15 seconds while the line is open, so it
	// counts, holds, renews and records nothing. An error means that it cannot
	// say, and until it can the page is told nothing. ctx ends after 5 seconds.
	MayRead(ctx context.Context, p Principal, reads []Access) ([]bool, error)
	// PersonOf names the person p acts for, as the app names them to
	// API.Moved; "" is nobody.
	PersonOf(p Principal) string
}

// ListVersion is the version a list is at. It is compared with another for
// being the same, and says nothing else.
type ListVersion string

// Bytes bounds a version.
func (ListVersion) Bytes() (lo, hi int) { return 1, 64 }

// ListsWord says at which version each list is that the caller asked for. One
// that is missing the caller may not read, or the server does not have.
type ListsWord struct {
	At map[string]ListVersion `json:"at"`
}

// listName is a kind that a page asks for.
type listName string

func (listName) Bytes() (lo, hi int) { return 1, maxKindName }

type listNames []listName

func (listNames) Count() (lo, hi int) { return 1, maxLists }

type listsQuery struct {
	// Kind is the kinds to tell of, as x-changes and List-Version name them.
	Kind listNames `json:"kind"`
}

// listCounts counts the moves of each list. The counts start anew with the process,
// under a random name, so no version of before a restart is one of after it.
type listCounts struct {
	reads map[string][]Access // by kind, the reads that name it
	all   map[string]uint64
	own   map[string]map[string]uint64 // by kind and person, for the lists that are one person's
	wake  chan struct{}
	start string
	mu    sync.Mutex
}

func newLists(t *Table) *listCounts {
	l := &listCounts{reads: map[string][]Access{}, all: map[string]uint64{}, own: map[string]map[string]uint64{}, wake: make(chan struct{}), start: rand.Text()[:12]}
	for i := range t.Endpoints {
		ep := &t.Endpoints[i]
		for _, k := range ep.Changes {
			l.reads[k] = append(l.reads[k], ep.Access)
			l.all[k] = 0
			if t.onePersons(ep) && l.own[k] == nil {
				l.own[k] = map[string]uint64{}
			}
		}
	}
	return l
}

// onePersons reports whether the lists ep names are each one person's.
func (t *Table) onePersons(ep *Endpoint) bool { return ep.Personal && !t.OnePerson }

// Moved says that the lists of a kind have changed. Call it once everybody can
// read the change, such as after the save, and every open page reads the list
// again. A kind no read's Changes names is ignored.
//
// Persons are for a list that is one person's, one whose reads are Personal:
// only they hear of it, and with none everybody does. The key of a row in their
// place reaches nobody. On any other list they say nothing.
func (a *API) Moved(kind string, persons ...string) {
	l := a.lists
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, known := l.all[kind]; !known {
		return
	}
	if own := l.own[kind]; own != nil && len(persons) > 0 {
		for _, p := range persons {
			own[p]++
		}
	} else {
		l.all[kind]++
	}
	close(l.wake)
	l.wake = make(chan struct{})
}

// at answers where kinds are for person, and a channel closed by the first move
// after that.
func (l *listCounts) at(kinds []string, person string) (at map[string]ListVersion, moved <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at = make(map[string]ListVersion, len(kinds))
	for _, k := range kinds {
		n, known := l.all[k]
		own := l.own[k]
		if !known || own != nil && person == "" {
			continue
		}
		v := l.start + "." + strconv.FormatUint(n, 10)
		if own != nil {
			v += "." + strconv.FormatUint(own[person], 10)
		}
		at[k] = ListVersion(v)
	}
	return at, l.wake
}

// versionLine is List-Version for a read of ep: an RFC 9651 dictionary.
func (a *API) versionLine(ep *Endpoint, p Principal) string {
	at, _ := a.lists.at(ep.Changes, a.personOf(p))
	var b strings.Builder
	for i, k := range slices.Sorted(maps.Keys(at)) {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k + `="` + string(at[k]) + `"`)
	}
	return b.String()
}

func (a *API) personOf(p Principal) string {
	if g, ok := a.o.guard.(ListGuard); ok && p.kind != ShapeAnonymous {
		return g.PersonOf(p)
	}
	return ""
}

// mayHear answers those of kinds that s's caller may hear of: the ones it could
// make a read of at this moment.
func (a *API) mayHear(ctx context.Context, s *scope, kinds listNames) ([]string, error) {
	may, asked, reads := a.lists.readsOf(s, kinds)
	if len(reads) == 0 {
		return may, nil
	}
	g, ok := a.o.guard.(ListGuard)
	if !ok {
		return nil, errors.New("the guard is no ListGuard")
	}
	ctx, cancel := context.WithTimeout(ctx, listsAsk)
	defer cancel()
	yes, err := g.MayRead(ctx, s.p, reads)
	if err != nil {
		return nil, err
	}
	if len(yes) != len(reads) {
		return nil, fmt.Errorf("the guard answered %d of %d reads", len(yes), len(reads))
	}
	for i, k := range asked {
		if yes[i] && !slices.Contains(may, k) {
			may = append(may, k)
		}
	}
	return may, nil
}

// readsOf sorts kinds: may are those with a Public read, and asked[i] is the one
// that reads[i], which s's caller could make by its class and scheme, is of.
func (l *listCounts) readsOf(s *scope, kinds listNames) (may, asked []string, reads []Access) {
	for _, name := range kinds {
		k := string(name)
		if slices.Contains(may, k) || slices.Contains(asked, k) {
			continue
		}
		if slices.ContainsFunc(l.reads[k], func(r Access) bool { return r.Class == Public }) {
			may = append(may, k)
			continue
		}
		for _, r := range l.reads[k] {
			if eligible(r, s.p, s.scheme) {
				asked, reads = append(asked, k), append(reads, cloneAccess(r))
			}
		}
	}
	return may, asked, reads
}

// cannotSay is the answer when the guard cannot say who may hear.
func (a *API) cannotSay(ctx context.Context, err error) *Error {
	a.logCannotSay(ctx, err)
	e := Unknown().refusal
	markIn(ctx).issue(e, false)
	return e
}

func (a *API) logCannotSay(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return // the caller has gone, or the server stops
	}
	a.log().ErrorContext(ctx, "httpwire.lists.guard_failed", "detail", "The guard could not say who may read the live lists: a new request is refused with accounts_unavailable, and a line that is open waits until the guard can say.", "error_type", errType(err))
}

// pageOpens tells the adapters that the caller has a page open, until end is
// called.
func (a *API) pageOpens(p Principal) (end func()) {
	var ends []func()
	if p.kind != ShapeKey {
		person := a.personOf(p)
		for _, u := range a.table.Adapters {
			if u.Adapter.PageOpen != nil {
				ends = append(ends, u.Adapter.PageOpen(person))
			}
		}
	}
	return func() {
		for _, end := range ends {
			end()
		}
	}
}

func (a *API) nowLists(ctx context.Context, kinds listNames) (ListsWord, error) {
	s := scopeOf(ctx)
	may, err := a.mayHear(ctx, s, kinds)
	if err != nil {
		return ListsWord{}, a.cannotSay(ctx, err)
	}
	a.pageOpens(s.p)()
	at, _ := a.lists.at(may, a.personOf(s.p))
	return ListsWord{At: at}, nil
}

// liveLists says where the lists are when the line opens, when one of them has
// moved and with every beat. It ends with the credential, at Shutdown, and when
// nobody reads it any more.
func (a *API) liveLists(w http.ResponseWriter, r *http.Request, kinds listNames) error {
	s := scopeOf(r.Context())
	ctx, done := a.sockets.open(r.Context())
	defer done()
	may, err := a.mayHear(ctx, s, kinds)
	if err != nil {
		a.table.Catalog.WriteError(w, r, a.cannotSay(ctx, err))
		return nil
	}
	defer a.pageOpens(s.p)()
	put(w.Header(), fieldValue{headerContentType, "text/event-stream"})
	w.Header().Set("X-Accel-Buffering", "no") // nginx and those like it hold a stream back without it
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		a.tellLists(ctx, w, s, kinds, may)
	}
	return nil
}

// tellLists says where the lists are until ctx ends or nobody takes a word.
func (a *API) tellLists(ctx context.Context, w http.ResponseWriter, s *scope, kinds listNames, may []string) {
	person, out := a.personOf(s.p), http.NewResponseController(w)
	beat := time.NewTicker(listsBeat)
	defer beat.Stop()
	for said := map[string]ListVersion(nil); ; {
		at, moved := a.lists.at(may, person)
		if said == nil || !maps.Equal(at, said) {
			if ctx.Err() != nil || !sayLists(w, out, at) {
				return
			}
			said = at
		}
		if !waited(ctx, listsGather) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-moved:
		case <-beat.C:
			said = nil
			var err error
			if may, err = a.mayHearAgain(ctx, s, kinds); err != nil {
				return
			}
		}
	}
}

// sayLists sends one word, and answers false when nobody took it in time. The
// limit is this word's alone: HTTP/2 ends a stream on which one runs out, also
// while nothing is written.
func sayLists(w io.Writer, out *http.ResponseController, at map[string]ListVersion) bool {
	word, err := json.Marshal(ListsWord{At: at})
	if err != nil {
		return false
	}
	_ = out.SetWriteDeadline(time.Now().Add(listsWrite))
	_, err = fmt.Fprintf(w, "event: lists\ndata: %s\n\n", word)
	if err != nil || out.Flush() != nil {
		return false
	}
	_ = out.SetWriteDeadline(time.Time{})
	return true
}

// mayHearAgain is mayHear for an open line, which waits until the guard can say.
// It fails only when ctx has ended.
func (a *API) mayHearAgain(ctx context.Context, s *scope, kinds listNames) ([]string, error) {
	may, err := a.mayHear(ctx, s, kinds)
	if err != nil {
		a.logCannotSay(ctx, err)
	}
	for err != nil {
		if !waited(ctx, listsRetry) {
			return nil, context.Cause(ctx)
		}
		may, err = a.mayHear(ctx, s, kinds)
	}
	return may, nil
}

// waited waits d, and answers false when ctx ended first.
func waited(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// listRows adds the two rows of the live lists, after the adapters' rows are in.
func (c *tableChecker) listRows() {
	t := c.t
	c.listKinds()
	if reflect.ValueOf(t.Lists).IsZero() {
		return
	}
	if t.derivedAs != nil && slices.ContainsFunc(t.Endpoints, func(ep Endpoint) bool { return ep.Name == listsLive }) {
		return // Derive made them the first time
	}
	access := cloneAccess(t.Lists)
	access.Passive = access.Class != Public
	word := reflect.TypeFor[ListsWord]()
	t.Areas = append(t.Areas, Area{Name: listsArea, Description: "Tells a page when a list it shows has changed, so that it reads the list again."})
	t.Endpoints = append(t.Endpoints, Endpoint{
		Name: listsLive, Method: http.MethodGet, Path: "/lists/live", Kind: Stream, Access: access,
		Summary: "Hear when a list changes",
		Description: "Says at which version each of the lists is: when the stream opens, after each change, and at least every 15 seconds. " +
			"A list shown at another version than the one said is read again. A list that is missing may not be read by the caller.",
		Query:  reflect.TypeFor[listsQuery](),
		Events: []Event{{Name: listsArea, Data: word}},
	}, Endpoint{
		Name: listsNow, Method: http.MethodGet, Path: "/lists/now", Kind: JSON, Access: cloneAccess(access),
		Summary:     "Ask at which version lists are",
		Description: "Answers once what " + listsLive + " says, for a client that cannot hold a stream open.",
		Query:       reflect.TypeFor[listsQuery](),
		Response:    word,
	})
}

// listKinds holds the lists that the reads name to one line that tells of them:
// each is one person's or everybody's, and somebody whom Lists admits could read
// it.
func (c *tableChecker) listKinds() {
	t := c.t
	personal := map[string]bool{}
	for i := range t.Endpoints {
		ep := &t.Endpoints[i]
		for _, k := range ep.Changes {
			own := t.onePersons(ep)
			if was, seen := personal[k]; seen && was != own {
				c.fail("%s: Changes names %q, which a Personal read names and one that is not: it is one person's list or everybody's", rowAt(ep), k)
			}
			personal[k] = own
		}
	}
	switch set := !reflect.ValueOf(t.Lists).IsZero(); {
	case !set && len(personal) > 0:
		c.fail("a read names Changes, and the table's Lists does not say who may be told of them")
	case !set:
	case len(personal) == 0:
		c.fail("the table's Lists is set, and no read names Changes")
	case len(personal) > maxLists:
		c.fail("the reads name %d lists in their Changes, and one line tells of at most %d", len(personal), maxLists)
	default:
		for _, k := range slices.Sorted(maps.Keys(personal)) {
			if !t.listReached(k) {
				c.fail("the table's Lists admits nobody who could make a read of %q, so no page would be told of it", k)
			}
		}
	}
}

// listReached reports whether somebody whom Lists admits could make a read of
// kind by its class and scheme.
func (t *Table) listReached(kind string) bool {
	return slices.ContainsFunc(t.Endpoints, func(ep Endpoint) bool {
		a, l := ep.Access, t.Lists
		if !slices.Contains(ep.Changes, kind) {
			return false
		}
		return a.Class == Public ||
			(admitsKey(a.Class) && admitsKey(l.Class) || a.Class != Key && l.Class != Key && l.Class != Public) &&
				slices.ContainsFunc(a.Schemes, func(s string) bool { return slices.Contains(l.Schemes, s) })
	})
}

// isListRow reports whether ep is one listRows made.
func (t *Table) isListRow(ep *Endpoint) bool {
	return !reflect.ValueOf(t.Lists).IsZero() && (ep.Name == listsLive || ep.Name == listsNow)
}

// listBindings binds the rows listRows made.
func (c *newChecker) listBindings(bound map[string]*Binding) {
	if reflect.ValueOf(c.t.Lists).IsZero() {
		return
	}
	live := Binding{
		name: listsLive, kind: bindStream, query: reflect.TypeFor[listsQuery](),
		produce: func(w http.ResponseWriter, r *http.Request, d *decoded) error {
			return scopeOf(r.Context()).api.liveLists(w, r, callOf[None, listsQuery, None, None](d).Query.Kind)
		},
	}
	now := Bind(listsNow, func(ctx context.Context, call Call[None, listsQuery, None, None]) (ListsWord, error) {
		return scopeOf(ctx).api.nowLists(ctx, call.Query.Kind)
	})
	bound[listsLive], bound[listsNow] = &live, &now
}

// lists refuses a table whose guard cannot say who may hear.
func (c *newChecker) lists() {
	if _, ok := c.o.guard.(ListGuard); ok || c.o.guard == nil {
		return
	}
	if ep := c.firstRow(func(ep *Endpoint) bool { return len(ep.Changes) > 0 && ep.Access.Class != Public }); ep != nil {
		c.fail("row %q: a read that names Changes and is not Public needs a guard that says who may hear of them (ListGuard)", ep.Name)
	}
}

// watch lets each adapter say what moves.
func (a *API) watch() {
	var stops []func()
	for _, u := range a.table.Adapters {
		if u.Adapter.Watch != nil {
			stops = append(stops, u.Adapter.Watch(a.Moved))
		}
	}
	a.unwatch = sync.OnceFunc(func() {
		for _, stop := range stops {
			stop()
		}
	})
}
