package messages

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/outbound/hook"
)

// outgoing is what the ways hear of one subject. There is one record for each,
// so that they hear the newest of it, and its end only when they heard it
// begin.
type outgoing struct { //nolint:govet // fieldalignment: the fields stand in the order they are read in
	Kind   string         `json:"kind"`
	Values map[string]any `json:"values,omitempty"`
	To     string         `json:"to"`
	At     time.Time      `json:"at"`
	Over   bool           `json:"over,omitempty"`
	// Counts what there was to say; a way has to hear the last one.
	N int `json:"n"`
	// When to look at it again; zero when every way has heard it.
	Due  time.Time            `json:"due,omitzero"`
	Ways map[string]*progress `json:"ways,omitempty"`
}

// progress is how far one way is with a subject.
type progress struct {
	Heard int       `json:"heard,omitempty"` // the last N that was taken
	Done  int       `json:"done,omitempty"`  // the last N that needs no more try
	Tries int       `json:"tries,omitempty"` // of the present one
	Next  time.Time `json:"next,omitzero"`   // not before then
	// A try has begun: it may have arrived even if the app died then.
	Begun bool `json:"begun,omitempty"`
}

const lateOut = 24 * time.Hour // what waited longer, as after a long stop, is no news

// outPauses are the waits after each try that failed.
var outPauses = []time.Duration{10 * time.Second, time.Minute, 10 * time.Minute}

// raiseOut notes in the app's save that the ways have something to hear.
func (m *Messages) raiseOut(tx *bolttable.Tx, k *Kind, msg *Message, values map[string]any, now time.Time) error {
	if m.cfg.Ways == nil || k.Needs == "" || msg.Person != 0 {
		return nil
	}
	key := outKey(msg.Kind, msg.Subject)
	o, _, err := m.kept.out.Get(tx.Read(), key)
	if err != nil {
		return err
	}
	due := now.Add(wait)
	if !o.Due.IsZero() && !o.Over && o.Due.Before(due) {
		due = o.Due // the same again and again must not put it off for ever
	}
	return m.kept.out.Put(tx, key, &outgoing{Kind: msg.Kind, Values: values, To: msg.To, At: now, N: o.N + 1, Due: due, Ways: o.again()})
}

// settleOut has the ways hear that it is over, those that heard of it.
func (m *Messages) settleOut(tx *bolttable.Tx, kind, subject string) error {
	if m.cfg.Ways == nil {
		return nil
	}
	key := outKey(kind, subject)
	o, ok, err := m.kept.out.Get(tx.Read(), key)
	if err != nil || !ok || o.Over {
		return err
	}
	begun := false
	for _, p := range o.Ways {
		begun = begun || p.Begun
	}
	if !begun {
		_, err = m.kept.out.Delete(tx, key)
		return err
	}
	o.Over, o.N, o.At, o.Due, o.Ways = true, o.N+1, m.now(), m.now(), o.again()
	return m.kept.out.Put(tx, key, &o)
}

// again keeps what the ways heard, for the next thing there is to say.
func (o *outgoing) again() map[string]*progress {
	for _, p := range o.Ways {
		p.Tries, p.Next = 0, time.Time{}
	}
	return o.Ways
}

func outKey(kind, subject string) string { return string(subjectKey(kind, subject)) }

// letter is one thing on its way to one way.
type letter struct {
	key string
	way *MessageWay
	o   outgoing
}

// runOut sends to the ways until ctx ends.
func (m *Messages) runOut(ctx context.Context) {
	for {
		next, err := m.outRound(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.cfg.Log.Error("messages for a chat could not be read; trying again in a minute", "err", err)
			next = time.Minute
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
		case <-m.wakeOut:
		case <-t.C:
		}
		t.Stop()
	}
}

// outRound begins to send what is due and says how long nothing more will be.
// Each way has one row, so that a slow service holds up nobody but itself.
func (m *Messages) outRound(ctx context.Context) (next time.Duration, _ error) {
	rows := map[string][]letter{}
	err := m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		clear(rows)
		cur, err := m.cfg.Ways.Section.In(tx.Read())
		if err != nil {
			return err
		}
		var keys []string
		now := m.now()
		next = time.Hour
		err = m.kept.outDue.Scan(tx.Read(), bolttable.Range{}, func(h bolttable.IndexHit[string]) (bool, error) {
			if at := dueTime(h.IndexKey); at.After(now) {
				next = min(next, at.Sub(now))
				return false, nil
			}
			keys = append(keys, h.RowKey)
			return len(keys) < most, nil
		})
		for _, key := range keys {
			if err != nil {
				break
			}
			var again time.Duration
			again, err = m.sort(tx, key, cur.Value.To, now, rows)
			next = min(next, again)
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	for id, all := range rows {
		go m.deliverOut(ctx, id, all)
	}
	return next, nil
}

// sort puts one record into the rows of the ways that have to hear it now, and
// says when to look at it again.
func (m *Messages) sort(tx *bolttable.Tx, key string, ways []MessageWay, now time.Time, rows map[string][]letter) (time.Duration, error) {
	o, ok, err := m.kept.out.Get(tx.Read(), key)
	if err != nil || !ok {
		return time.Hour, err
	}
	k, known := m.kind(o.Kind)
	o.Due = time.Time{}
	if o.Ways == nil {
		o.Ways = map[string]*progress{}
	}
	if !known || now.Sub(o.At) > lateOut {
		ways = nil
	}
	for i := range ways {
		w := &ways[i]
		if !w.wants(&k) || !o.owed(w) {
			continue
		}
		at, right := m.enter(&o, w, now)
		if right {
			rows[w.ID] = append(rows[w.ID], letter{key, w, o})
		}
		o.Due = sooner(o.Due, at)
	}
	if o.Due.IsZero() && (o.Over || len(o.Ways) == 0) { // nobody waits for more
		_, err = m.kept.out.Delete(tx, key)
		return time.Hour, err
	}
	next := time.Hour
	if !o.Due.IsZero() {
		next = o.Due.Sub(now)
	}
	return next, m.kept.out.Put(tx, key, &o)
}

// sooner is the first of two times, one of them perhaps none.
func sooner(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

// enter says whether a way can hear it right away, and when to look at it again.
func (m *Messages) enter(o *outgoing, w *MessageWay, now time.Time) (again time.Time, right bool) {
	p := o.Ways[w.ID]
	if p == nil {
		p = &progress{}
		o.Ways[w.ID] = p
	}
	if p.Next.After(now) {
		return p.Next, false
	}
	right = !m.busy(w.ID)
	p.Begun = p.Begun || right
	return now.Add(time.Minute), right // when the app dies meanwhile; else its row says when it is through
}

// owed reports whether a way has still to hear this: the end only one that
// wants it and has heard the begin.
func (o *outgoing) owed(w *MessageWay) bool {
	p := o.Ways[w.ID]
	switch {
	case p != nil && p.Done >= o.N:
		return false
	case o.Over:
		return w.Over && p != nil && p.Heard > 0
	}
	return true
}

func (m *Messages) busy(way string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sending[way]
}

// deliverOut sends one after another to one way.
func (m *Messages) deliverOut(ctx context.Context, way string, all []letter) {
	m.mu.Lock()
	if m.sending[way] {
		m.mu.Unlock()
		return
	}
	m.sending[way] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.sending, way)
		m.mu.Unlock()
		m.stirOut()
	}()
	for i := range all {
		l := &all[i]
		sent := m.post(ctx, l)
		if ctx.Err() != nil {
			return // the next start goes on with it
		}
		if err := m.noteOut(ctx, l, sent); err != nil {
			m.cfg.Log.Error("a message may go to a chat twice", "kind", l.o.Kind, "err", err)
		}
	}
}

// errTooOften is a message that is not sent, since there were so many.
var errTooOften = errors.New("messages: too many of a kind")

func (m *Messages) post(ctx context.Context, l *letter) error {
	k, _ := m.kind(l.o.Kind)
	of := m.words.in(english)
	title, text := say(of, &k, l.o.Values, hook.Plain)
	msg := &hook.Message{
		App: m.cfg.App, Title: title, Text: cmp.Or(text, title), Kind: k.Name, Level: string(k.Level), State: "raised",
		Link: m.link(l.o.To), Time: l.o.At, Values: l.o.Values, Priority: map[MessageLevel]int{Urgent: 5, Important: 4}[k.Level],
	}
	if l.o.Over {
		over := cmp.Or(of["over"], "Over: {text}")
		msg.Title, msg.Text = strings.ReplaceAll(over, "{text}", title), strings.ReplaceAll(over, "{text}", msg.Text)
		msg.State, msg.Priority = "over", 3
	} else if l.o.Ways[l.way.ID].Tries == 0 {
		switch n := m.often("way " + l.way.ID + " " + k.Name); {
		case n > sameKind+1:
			return errTooOften
		case n > sameKind:
			msg.Title, msg.Text, msg.Link = m.cfg.App, cmp.Or(of["more"], "There are more."), m.link("/")
		}
	}
	return m.out.Send(ctx, l.way.hook(), msg)
}

// noteOut writes down how it went.
func (m *Messages) noteOut(ctx context.Context, l *letter, sent error) error {
	no, failed := errors.AsType[*hook.Error](sent)
	if failed {
		m.cfg.Log.Warn("a message was not taken", "way", l.way.Name, "kind", l.o.Kind, "err", sent)
	}
	now := m.now()
	defer m.tellWays()
	return m.cfg.DB.Update(ctx, func(tx *bolttable.Tx) error {
		if !errors.Is(sent, errTooOften) {
			if err := m.kept.results.Put(tx, l.way.ID, resultOf(now, sent)); err != nil {
				return err
			}
		}
		o, ok, err := m.kept.out.Get(tx.Read(), l.key)
		if err != nil || !ok || o.Ways[l.way.ID] == nil {
			return err
		}
		p := o.Ways[l.way.ID]
		switch {
		case failed && no.Again() && o.N == l.o.N && p.Tries < len(outPauses):
			p.Next = now.Add(max(outPauses[p.Tries], min(no.RetryAfter, stale)))
			p.Tries++
		case sent == nil:
			p.Heard, p.Done = l.o.N, l.o.N
		default:
			p.Done = l.o.N
		}
		o.Due = now // the next round sorts it anew
		return m.kept.out.Put(tx, l.key, &o)
	})
}

func resultOf(now time.Time, sent error) *MessageWayResult {
	r := &MessageWayResult{At: now, Taken: sent == nil}
	if no, ok := errors.AsType[*hook.Error](sent); ok {
		r.Code, r.Status = no.Code, no.Status
		if no.Code == hook.Unreachable {
			r.Cause = no.Cause.String()
		}
	}
	return r
}

func (m *Messages) stirOut() {
	select {
	case m.wakeOut <- struct{}{}:
	default:
	}
}

// often says the how many-th this is lately of what key names.
func (m *Messages) often(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for of, at := range m.lately {
		at = slices.DeleteFunc(at, func(t time.Time) bool { return now.Sub(t) >= sameWithin })
		if m.lately[of] = at; len(at) == 0 {
			delete(m.lately, of)
		}
	}
	if len(m.lately[key]) <= sameKind+1 {
		m.lately[key] = append(m.lately[key], now)
	}
	return len(m.lately[key])
}
