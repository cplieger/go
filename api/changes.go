package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Changes tells open pages and agents that something changed, so that they
// read it again. It says what kind of thing, never what it is now: there is
// nothing to catch up after a break, only to read again.
//
// Set it as Config.Changes; the call changes.watch comes with it.
type Changes struct {
	app   string
	kinds []*Kind

	mu        sync.Mutex
	listeners map[*listener]bool
}

// Kind is a kind of thing that changes, such as titles.
type Kind struct {
	name, needs string
	slowest     time.Duration
	of          *Changes
}

// Within tells a change of the kind after d at the latest, also while it never
// comes to rest: a second for something that shows its progress, a quarter of
// one at least. Without it that can grow to five seconds. It returns k.
func (k *Kind) Within(d time.Duration) *Kind { k.slowest = max(d, gather); return k }

// NewChanges starts with the version of the app, which every listener hears
// first: an open page that is older can offer to load itself anew.
func NewChanges(appVersion string) *Changes {
	return &Changes{app: appVersion, listeners: map[*listener]bool{}}
}

// Kind adds a kind before New. Nobody hears of it who lacks needs, the
// permission to read it (or SignedIn).
func (c *Changes) Kind(name, needs string) *Kind {
	k := &Kind{name: name, needs: needs, slowest: gatherMax, of: c}
	c.kinds = append(c.kinds, k)
	return k
}

// Changed tells it to everybody who listens: these things of the kind, or
// with no id everything of it. Call it after the change was saved, or
// whenever what a page shows is different now.
func (k *Kind) Changed(ids ...string) {
	k.of.mu.Lock()
	defer k.of.mu.Unlock()
	for l := range k.of.listeners {
		l.hear(k, ids)
	}
}

// Restart ends every line. Whoever listened comes back and reads everything
// again; that is right when nobody knows what was saved.
func (c *Changes) Restart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for l := range c.listeners {
		l.end()
	}
}

// ChangeWord says what a ChangeMessage means.
type ChangeWord string

const wordReady, wordChanged = "ready", "changed"

// Values lists the words.
func (ChangeWord) Values() []string { return []string{wordReady, wordChanged} }

// ChangeMessage is what changes.watch sends.
type ChangeMessage struct {
	// ready comes first and after every break: read again everything you
	// show. changed names what to read again.
	What ChangeWord `json:"what"`
	Kind string     `json:"kind,omitempty"`
	// The one thing that changed; without it, everything of the kind may have.
	ID string `json:"id,omitempty"`
	// With ready: the version of the app and of its calls.
	App string `json:"app,omitempty"`
	API string `json:"api,omitempty"`
}

const (
	gather    = 250 * time.Millisecond // so long the first change of a kind waits for others
	gatherMax = 5 * time.Second        // and so long when the kind never comes to rest, see Within
	oneByOne  = 20                     // more things at once are "everything"
)

func (c *Changes) call(version string) (Call, error) {
	var needs, names []string
	for _, k := range c.kinds {
		if k.name == "" || slices.Contains(names, k.name) {
			return Call{}, fmt.Errorf("a kind of change needs a name of its own, not %q", k.name)
		}
		names = append(names, k.name)
		if k.needs != SignedIn && !slices.Contains(needs, k.needs) {
			needs = append(needs, k.needs)
		}
	}
	return Call{
		Name: "changes.watch", Method: "GET", Path: "/api/changes", Needs: SignedIn, MayNeed: needs,
		About:  "Says what changed, so that you read it again. You hear only of what you may read. Kinds: " + strings.Join(names, ", ") + ".",
		Handle: Do(func(ctx context.Context, _ struct{}) (Stream[ChangeMessage], error) { return c.listen(ctx, version) }),
	}, nil
}

func (c *Changes) listen(ctx context.Context, version string) (Stream[ChangeMessage], error) {
	mine := map[*Kind]*news{}
	var grants []context.Context // the line ends with the first of them
	for _, k := range c.kinds {
		var no *Error
		who, err := Caller(ctx), error(nil)
		if k.needs != SignedIn {
			who, err = may(ctx, k.needs)
		}
		switch {
		case err == nil:
			mine[k] = &news{gap: gather}
			if who != nil && who.Context != nil {
				grants = append(grants, who.Context)
			}
		case !errors.As(err, &no) || no.Code.Status != 403:
			return nil, err
		}
	}
	return func(ctx context.Context, send func(string, ChangeMessage) error) error {
		ctx, end := context.WithCancel(ctx)
		defer end()
		defer endWith(end, grants)()
		l := &listener{news: mine, end: end, wake: make(chan struct{}, 1)}
		c.mu.Lock() // from here on nothing is missed; what came before is read after ready
		c.listeners[l] = true
		c.mu.Unlock()
		defer func() { c.mu.Lock(); delete(c.listeners, l); c.mu.Unlock() }()
		if err := send("", ChangeMessage{What: wordReady, App: c.app, API: version}); err != nil {
			return err
		}
		return l.tell(ctx, &c.mu, send)
	}, nil
}

// listener is one open line. Its news are guarded by Changes.mu and never
// more than a few names per kind, however slowly the other side reads.
type listener struct {
	news map[*Kind]*news
	wake chan struct{}
	end  func()
}

// news is what a listener has not heard yet of one kind.
type news struct {
	waiting bool
	ids     []string  // nil is everything
	due     time.Time // when it may be told
	told    time.Time
	gap     time.Duration
}

func (l *listener) hear(k *Kind, ids []string) {
	n := l.news[k]
	if n == nil {
		return // not theirs to know
	}
	if len(ids) == 0 || len(ids) > oneByOne {
		ids = nil // everything, before anybody walks a long list
	}
	switch {
	case !n.waiting:
		n.waiting, n.ids = true, append([]string{}, ids...)
		n.due = time.Now().Add(gather)
		if t := n.told.Add(n.gap); t.After(n.due) {
			n.due = t
		}
	case n.ids != nil:
		for _, id := range ids {
			if !slices.Contains(n.ids, id) {
				n.ids = append(n.ids, id)
			}
		}
	}
	if len(ids) == 0 || len(n.ids) > oneByOne {
		n.ids = nil
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// tell sends the news as they fall due. A kind that never comes to rest is
// told less and less often.
func (l *listener) tell(ctx context.Context, mu *sync.Mutex, send func(string, ChangeMessage) error) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.wake:
		case <-timer.C:
		}
		mu.Lock()
		out, next := l.due(time.Now())
		mu.Unlock()
		timer.Reset(next)
		for _, m := range out {
			if err := send("", m); err != nil {
				return err
			}
		}
	}
}

// due takes the news that may be told now, and says how long the next ones
// have to wait.
func (l *listener) due(now time.Time) (out []ChangeMessage, next time.Duration) {
	next = time.Hour
	for k, n := range l.news {
		if !n.waiting {
			continue
		}
		if wait := n.due.Sub(now); wait > 0 {
			next = min(next, wait)
			continue
		}
		if n.ids == nil {
			out = append(out, ChangeMessage{What: wordChanged, Kind: k.name})
		}
		for _, id := range n.ids {
			out = append(out, ChangeMessage{What: wordChanged, Kind: k.name, ID: id})
		}
		if now.Sub(n.told) <= 2*n.gap {
			n.gap = min(2*n.gap, k.slowest)
		} else {
			n.gap = gather
		}
		n.waiting, n.told = false, now
	}
	return out, next
}
