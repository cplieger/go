// Package problem is an app's list of what is wrong right now: a key that a
// site refuses, a server that does not answer, a folder that is away. The
// app says it when it notices, and says when it is right again:
//
//	open.Set("key_refused", "opensubtitles", nil)
//	open.Clear("key_refused", "opensubtitles") // after each time it worked
//
// From the list come the call problems.list and its change messages (package
// parts/problems), the number app_condition for alarms (Numbers), and a line
// in the log at the begin and at the end. None of it makes the app
// unhealthy: a restart repairs none of these.
package problem

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/process/measure"
)

// ProblemKind is one sort of problem an app can have.
type ProblemKind struct { //nolint:revive // the name goes over the wire, where it stands alone
	Code  string `json:"code"`
	About string `json:"about"` // what is wrong and what helps, for who reads no page
	Grave bool   `json:"grave"` // something does not work, rather than works less well
	// Where it is repaired: the name of a call or of a section of the
	// settings, never an address. Empty if nothing in the app repairs it.
	Where string `json:"where,omitempty"`
}

// Problem is something that is wrong now.
type Problem struct {
	Code string `json:"code"`
	// Which one of many things it is about, empty if there is only one. It is
	// on the numbers page too: a number or a short name, no title or address.
	ID    string    `json:"id,omitempty"`
	Grave bool      `json:"grave"`
	Since time.Time `json:"since"`
	// What there is to say about it, such as a site's name. Everybody who may
	// see problems sees it, and it stands in the log.
	Values map[string]string `json:"values,omitempty"`
}

// Config is what a List is built from.
type Config struct {
	Kinds []ProblemKind
	// State is what Save got last, so that a restart does not make old
	// problems look new. One that is over by then must be cleared like any
	// other: call Clear or Keep whenever you know, not only after a Set.
	State []Problem
	Save  func([]Problem) error
	// Changed is called after each change, with open false when the problem
	// is over. It must not block.
	Changed func(p Problem, open bool)
	Log     *slog.Logger // nil is slog.Default()
}

// List holds the open problems. Its methods are safe for concurrent use.
type List struct {
	cfg    Config
	saving sync.Mutex // held around Save, taken before mu
	mu     sync.Mutex
	open   []Problem
}

// New returns the List of cfg.
func New(cfg Config) *List {
	cfg.Log = cmp.Or(cfg.Log, slog.Default())
	l := &List{cfg: cfg}
	for _, p := range cfg.State {
		if k, ok := l.kind(p.Code); ok { // one an older version knew is gone
			p.Grave = k.Grave
			l.open = append(l.open, p)
		}
	}
	return l
}

func (l *List) kind(code string) (ProblemKind, bool) {
	i := slices.IndexFunc(l.cfg.Kinds, func(k ProblemKind) bool { return k.Code == code })
	if i < 0 {
		return ProblemKind{}, false
	}
	return l.cfg.Kinds[i], true
}

// Kinds are all kinds the app has.
func (l *List) Kinds() []ProblemKind { return slices.Clone(l.cfg.Kinds) }

// Set says that something is wrong. Saying it again changes only what there
// is to say about it. A code no kind has is a mistake in the program and
// panics.
func (l *List) Set(code, id string, values map[string]string) {
	k, ok := l.kind(code)
	if !ok {
		panic(fmt.Sprintf("problem: no kind has the code %q", code))
	}
	p := Problem{Code: code, ID: id, Grave: k.Grave, Values: maps.Clone(values), Since: time.Now().UTC().Truncate(time.Second)}
	l.mu.Lock()
	i := slices.IndexFunc(l.open, func(o Problem) bool { return o.Code == code && o.ID == id })
	switch {
	case i < 0:
		l.open = append(l.open, p)
	case maps.Equal(l.open[i].Values, values):
		l.mu.Unlock()
		return
	default:
		p.Since = l.open[i].Since
		l.open[i] = p
	}
	l.mu.Unlock()
	if i < 0 {
		l.cfg.Log.Warn("a problem began", "problem", code, "id", id, "values", values)
	}
	l.changed([]Problem{p}, true)
}

// Clear says that something is right. It does nothing if it was.
func (l *List) Clear(code, id string) {
	l.clear(func(p Problem) bool { return p.Code == code && p.ID == id })
}

// Keep clears every problem of code but those of ids, for an app that has
// just looked at everything, or whose settings no longer name some of it.
func (l *List) Keep(code string, ids ...string) {
	l.clear(func(p Problem) bool { return p.Code == code && !slices.Contains(ids, p.ID) })
}

func (l *List) clear(over func(Problem) bool) {
	var gone []Problem
	l.mu.Lock()
	l.open = slices.DeleteFunc(l.open, func(p Problem) bool {
		if over(p) {
			gone = append(gone, p)
			return true
		}
		return false
	})
	l.mu.Unlock()
	if gone == nil {
		return
	}
	for _, p := range gone {
		l.cfg.Log.Info("a problem is over", "problem", p.Code, "id", p.ID, "lasted", time.Since(p.Since).Round(time.Second).String())
	}
	l.changed(gone, false)
}

func (l *List) changed(all []Problem, open bool) {
	if l.cfg.Save != nil {
		l.saving.Lock()
		if err := l.cfg.Save(l.Open()); err != nil {
			l.cfg.Log.Warn("the open problems were not saved", "error", err)
		}
		l.saving.Unlock()
	}
	if l.cfg.Changed != nil {
		for _, p := range all {
			l.cfg.Changed(p, open)
		}
	}
}

// Open returns what is wrong now: the grave ones first, then the oldest.
func (l *List) Open() []Problem {
	l.mu.Lock()
	defer l.mu.Unlock()
	open := slices.Clone(l.open)
	for i := range open {
		open[i].Values = maps.Clone(open[i].Values)
	}
	slices.SortStableFunc(open, func(a, b Problem) int {
		if a.Grave != b.Grave {
			if a.Grave {
				return -1
			}
			return 1
		}
		return a.Since.Compare(b.Since)
	})
	return open
}

// Numbers adds app_condition{code,id}: 1 for each open problem, and 0 without
// an id for each kind that has none, so that an alarm can tell "all is well"
// from "nobody answers".
func (l *List) Numbers(r *measure.Registry) {
	g := r.Gauge("condition", "1 for each open problem, 0 for each kind that has none.", measure.Label{Name: "code"}, measure.Label{Name: "id"})
	r.Read("conditions", func(context.Context) error {
		open := l.Open()
		g.Replace(func(set func(float64, ...string)) {
			for _, k := range l.cfg.Kinds {
				if !slices.ContainsFunc(open, func(p Problem) bool { return p.Code == k.Code }) {
					set(0, k.Code, "")
				}
			}
			for _, p := range open {
				set(1, p.Code, p.ID)
			}
		})
		return nil
	})
}
